// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/opentofulib/lang"
	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

// The files of Terragrunt Stacks. Their content is not known to Terramate.
const (
	stackFileName  = "terragrunt.stack.hcl"
	valuesFileName = "terragrunt.values.hcl"
)

// maxParentFolders is the number of folders that find_in_parent_folders
// checks before it gives up.
const maxParentFolders = 100

// anyParam is the parameter of a function that accepts all arguments and is
// also called when an argument is not known.
var anyParam = &function.Parameter{
	Name:             "args",
	Type:             cty.DynamicPseudoType,
	AllowNull:        true,
	AllowUnknown:     true,
	AllowDynamicType: true,
	AllowMarked:      true,
}

// knownParam is the parameter of a function that accepts all arguments. The
// function is not called when an argument is not known, its result is not
// known then.
var knownParam = &function.Parameter{
	Name:      "args",
	Type:      cty.DynamicPseudoType,
	AllowNull: true,
}

// unsupportedFuncs are the functions of Terragrunt that change detection
// does not support yet, with the types of their results and the arguments
// that Terragrunt accepts. Their results are only known when Terragrunt
// runs, or Terramate does not compute them. A fact that depends on one of
// them is an error.
var unsupportedFuncs = map[string]unsupportedSpec{
	"get_terraform_command":                        {ret: cty.String},
	"get_terraform_cli_args":                       {ret: cty.List(cty.String)},
	"get_working_dir":                              {ret: cty.String},
	"get_default_retryable_errors":                 {ret: cty.List(cty.String)},
	"get_terraform_commands_that_need_vars":        {ret: cty.List(cty.String)},
	"get_terraform_commands_that_need_locking":     {ret: cty.List(cty.String)},
	"get_terraform_commands_that_need_input":       {ret: cty.List(cty.String)},
	"get_terraform_commands_that_need_parallelism": {ret: cty.List(cty.String)},
	// Terramate does not run commands: what they output, and what they
	// read, is not known.
	"run_cmd": {
		ret:      cty.String,
		varParam: &function.Parameter{Name: "args", Type: cty.String},
		minArgs:  1,
	},
}

// unsupportedSpec is the type of the result of a function that change
// detection does not support yet, and the arguments that it accepts.
type unsupportedSpec struct {
	ret      cty.Type
	params   []function.Parameter
	varParam *function.Parameter
	// minArgs and maxArgs, if not 0, are the least and the most number
	// of arguments of a call that takes varParam.
	minArgs int
	maxArgs int
}

// unsupportedTofuFuncs are the OpenTofu functions that change detection does
// not support yet, with the types of their results. They return another
// value each time, or one that depends on the directory that Terragrunt
// runs in. They are also not supported in the namespace core::. Their
// parameters are the ones of OpenTofu.
var unsupportedTofuFuncs = map[string]unsupportedSpec{
	"timestamp": {ret: cty.String},
	"uuid":      {ret: cty.String},
	// The cost is optional: OpenTofu takes it as a variadic parameter.
	"bcrypt":  {ret: cty.String, maxArgs: 2},
	"abspath": {ret: cty.String},
}

// tofuContext returns the evaluation context with the OpenTofu functions for
// files in the directory basedir.
func (x *Extractor) tofuContext(basedir string) *hcl.EvalContext {
	if ctx, ok := x.tofuFuncs.Load(basedir); ok {
		return ctx.(*hcl.EvalContext)
	}
	scope := &lang.Scope{BaseDir: basedir}
	ctx, _ := x.tofuFuncs.LoadOrStore(basedir, &hcl.EvalContext{Functions: scope.Functions()})
	return ctx.(*hcl.EvalContext)
}

// evalContext returns the context that the expressions of the file are
// evaluated in.
func (s *scope) evalContext(vars map[string]cty.Value) *hcl.EvalContext {
	tofu := s.run.x.tofuContext(filepath.Dir(s.file.path))
	if s.funcs == nil {
		s.funcs = s.functions(tofu.Functions)
	}
	ctx := tofu.NewChild()
	ctx.Functions = s.funcs
	ctx.Variables = vars
	return ctx
}

// functions returns the functions of the scope that are not the plain
// OpenTofu functions.
func (s *scope) functions(tofu map[string]function.Function) map[string]function.Function {
	funcs := map[string]function.Function{}

	for _, name := range tofuReadFuncs {
		funcs[name] = s.tracked(name, tofu[name])
		funcs[corePrefix+name] = funcs[name]
	}
	funcs[funcPathexpand] = s.pathexpandFunc()
	funcs[corePrefix+funcPathexpand] = funcs[funcPathexpand]
	// The templates are rendered with the functions that record the files
	// that they read.
	templateFuncs := s.templateFuncs(tofu, 0)
	for _, name := range []string{funcTemplatefile, funcTemplatestring} {
		funcs[name] = templateFuncs[name]
		funcs[corePrefix+name] = templateFuncs[name]
	}

	// try records when it does not evaluate calls of reading functions.
	funcs[funcTry] = s.tryFunc()
	funcs[corePrefix+funcTry] = funcs[funcTry]

	// Functions that read or locate files.
	funcs[funcFindInParentFolders] = s.findInParentFoldersFunc()
	funcs[funcReadTerragruntConfig] = s.tracked(funcReadTerragruntConfig, s.readTerragruntConfigFunc())
	funcs[funcReadTfvarsFile] = s.tracked(funcReadTfvarsFile, stringFunc(s.readTfvarsFile))
	funcs[funcMarkAsRead] = s.tracked(funcMarkAsRead, stringFunc(func(params []string) (string, error) {
		if len(params) != 1 {
			return "", errors.E("mark_as_read expects 1 argument but got %d", len(params))
		}
		return params[0], nil
	}))
	funcs[funcMarkGlobAsRead] = s.unsupportedFunc(funcMarkGlobAsRead, unsupportedSpec{ret: cty.List(cty.String), varParam: anyParam})
	funcs[funcSopsDecryptFile] = s.tracked(funcSopsDecryptFile,
		s.unsupportedFunc(funcSopsDecryptFile, unsupportedSpec{ret: cty.String, varParam: anyParam}))

	// Paths.
	funcs["get_terragrunt_dir"] = stringFunc(func([]string) (string, error) {
		return filepath.ToSlash(filepath.Dir(s.cfgPath)), nil
	})
	funcs["get_original_terragrunt_dir"] = stringFunc(func([]string) (string, error) {
		return filepath.ToSlash(filepath.Dir(s.run.original)), nil
	})
	funcs["get_parent_terragrunt_dir"] = stringFunc(s.parentTerragruntDir)
	funcs["path_relative_to_include"] = stringFunc(s.pathRelativeToInclude)
	funcs["path_relative_from_include"] = stringFunc(s.pathRelativeFromInclude)
	funcs["get_repo_root"] = stringFunc(func([]string) (string, error) {
		return s.repoRoot()
	})
	funcs["get_path_from_repo_root"] = stringFunc(func([]string) (string, error) {
		root, err := s.repoRoot()
		if err != nil {
			return "", err
		}
		return relPath(root, filepath.Dir(s.cfgPath))
	})
	funcs["get_path_to_repo_root"] = stringFunc(func([]string) (string, error) {
		root, err := s.repoRoot()
		if err != nil {
			return "", err
		}
		return relPath(filepath.Dir(s.cfgPath), root)
	})
	funcs["to_slash"] = stringFunc(func(params []string) (string, error) {
		if len(params) != 1 {
			return "", errors.E("to_slash expects 1 argument but got %d", len(params))
		}
		return filepath.ToSlash(params[0]), nil
	})
	funcs["from_slash"] = stringFunc(func(params []string) (string, error) {
		if len(params) != 1 {
			return "", errors.E("from_slash expects 1 argument but got %d", len(params))
		}
		return filepath.FromSlash(params[0]), nil
	})

	// Constants.
	funcs["get_platform"] = stringFunc(func([]string) (string, error) {
		return runtime.GOOS, nil
	})
	funcs["deep_merge"] = deepMergeFunc()
	funcs["constraint_check"] = constraintCheckFunc()
	funcs["base64gzip_compat"] = tofu["base64gzip"]

	// Environment.
	funcs["get_env"] = s.getEnvFunc()

	// The --source flag, which the environment sets as it redirects the
	// source of the module.
	funcs["get_terragrunt_source_cli_flag"] = stringFunc(func([]string) (string, error) {
		return s.run.firstEnv(envSource, envSourceDeprecated), nil
	})

	for name, spec := range unsupportedFuncs {
		funcs[name] = s.unsupportedFunc(name, spec)
	}
	s.addUnsupportedTofuFuncs(funcs, tofu)

	// The AWS identity, which Terramate only asks AWS for when a fact
	// needs it.
	for _, name := range awsFuncs {
		funcs[name] = s.awsFunc(name)
	}

	// All other functions are not known to Terramate.
	for name := range s.file.calls {
		if _, ok := funcs[name]; ok {
			continue
		}
		if _, ok := tofu[name]; ok {
			continue
		}
		funcs[name] = s.unknownFunc(cty.DynamicPseudoType, "the function "+name+" is not known to Terramate")
	}
	return funcs
}

// unknownFunc returns a function whose result is not known, for the given
// reason.
func (s *scope) unknownFunc(retType cty.Type, reason string) function.Function {
	return function.New(&function.Spec{
		VarParam: anyParam,
		Type:     function.StaticReturnType(retType),
		Impl: func(_ []cty.Value, retType cty.Type) (cty.Value, error) {
			s.run.reason("%s", reason)
			return cty.UnknownVal(retType), nil
		},
	})
}

// unsupportedFunc returns the function with the given name, which change
// detection does not support yet. Its result is not known. It takes the
// arguments that the function takes, so that a call that Terragrunt rejects
// fails.
func (s *scope) unsupportedFunc(name string, spec unsupportedSpec) function.Function {
	params := make([]function.Parameter, len(spec.params))
	for i, param := range spec.params {
		params[i] = anyValue(param)
	}
	var varParam *function.Parameter
	if spec.varParam != nil {
		param := anyValue(*spec.varParam)
		varParam = &param
	}
	reason := unsupportedReason(name + "()")
	return function.New(&function.Spec{
		Params:   params,
		VarParam: varParam,
		Type:     function.StaticReturnType(spec.ret),
		Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
			if len(args) < spec.minArgs {
				return cty.UnknownVal(retType), errors.E("%s expects at least %d argument(s)", name, spec.minArgs)
			}
			if spec.maxArgs > 0 && len(args) > spec.maxArgs {
				return cty.UnknownVal(retType), errors.E("%s expects at most %d argument(s)", name, spec.maxArgs)
			}
			s.run.reason("%s", reason)
			return cty.UnknownVal(retType), nil
		},
	})
}

// addUnsupportedTofuFuncs adds to funcs the OpenTofu functions that change
// detection does not support yet, also in the namespace core::. They take
// the arguments of the functions in tofu.
func (s *scope) addUnsupportedTofuFuncs(funcs, tofu map[string]function.Function) {
	for name, spec := range unsupportedTofuFuncs {
		tofuFunc := tofu[name]
		spec.params = tofuFunc.Params()
		spec.varParam = tofuFunc.VarParam()
		funcs[name] = s.unsupportedFunc(name, spec)
		funcs[corePrefix+name] = funcs[name]
	}
}

// anyValue returns param, which also accepts values that are not known or
// whose type is not known, so that the function records why its result is
// not known.
func anyValue(param function.Parameter) function.Parameter {
	param.AllowUnknown = true
	param.AllowDynamicType = true
	param.AllowMarked = true
	return param
}

// stringFunc returns a function that takes strings and returns a string.
func stringFunc(impl func(params []string) (string, error)) function.Function {
	return function.New(&function.Spec{
		VarParam: knownParam,
		Type:     function.StaticReturnType(cty.String),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			params, err := stringParams(args)
			if err != nil {
				return cty.UnknownVal(cty.String), err
			}
			res, err := impl(params)
			if err != nil {
				return cty.UnknownVal(cty.String), err
			}
			return cty.StringVal(res), nil
		},
	})
}

func stringParams(args []cty.Value) ([]string, error) {
	params := make([]string, len(args))
	for i, arg := range args {
		param, ok := asString(arg)
		if !ok {
			return nil, function.NewArgErrorf(i, "a string is expected")
		}
		params[i] = param
	}
	return params, nil
}

// findInParentFoldersFunc returns the function find_in_parent_folders. The
// file that it finds is recorded as read.
func (s *scope) findInParentFoldersFunc() function.Function {
	return function.New(&function.Spec{
		VarParam: anyParam,
		Type:     function.StaticReturnType(cty.String),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			if len(args) > 0 && !args[0].IsKnown() {
				s.run.unknownReads++
				return cty.UnknownVal(cty.String), nil
			}
			known := args
			if len(args) > 1 && !args[1].IsKnown() {
				known = args[:1]
			}
			params, err := stringParams(known)
			if err != nil {
				return cty.UnknownVal(cty.String), err
			}
			if len(args) > 2 {
				return cty.UnknownVal(cty.String),
					errors.E("find_in_parent_folders expects up to 2 arguments but got %d", len(args))
			}
			found, ok := s.findInParentFolders(params)
			switch {
			case ok:
				s.run.read(found)
				return cty.StringVal(filepath.ToSlash(found)), nil
			case len(args) > 1:
				// The fallback is the result. It may not be known.
				if !args[1].IsKnown() {
					return cty.UnknownVal(cty.String), nil
				}
				return cty.StringVal(params[1]), nil
			}
			name := DefaultConfigNames[0]
			if len(params) > 0 {
				name = params[0]
			}
			return cty.UnknownVal(cty.String),
				errors.E("%s was not found in a parent folder of %s", name, s.cfgPath)
		},
	})
}

// findInParentFolders looks for the file in the folders above the current
// configuration, as Terragrunt does. The files that it does not find on the
// way are recorded as absent.
func (s *scope) findInParentFolders(params []string) (string, bool) {
	dir := filepath.Dir(s.cfgPath)
	for i := 0; i < maxParentFolders; i++ {
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent

		if len(params) == 0 {
			// Either of the names of a configuration file is found.
			lookedAt := configLookup(dir)
			found := lookedAt[len(lookedAt)-1]
			if fileExists(found) {
				s.recordAbsent(lookedAt[:len(lookedAt)-1])
				return found, true
			}
			s.recordAbsent(lookedAt)
			continue
		}
		candidate := filepath.Join(dir, filepath.FromSlash(params[0]))
		if _, err := os.Stat(candidate); err == nil {
			return candidate, true
		}
		s.recordAbsent([]string{candidate})
	}
	return "", false
}

// recordAbsent records files that were looked for and not found.
func (s *scope) recordAbsent(paths []string) {
	for _, path := range paths {
		s.run.absent[filepath.Clean(path)] = struct{}{}
	}
}

func (s *scope) pathRelativeToInclude(params []string) (string, error) {
	inc, err := s.selectedInclude(params)
	if err != nil {
		return "", err
	}
	if inc == nil {
		return ".", nil
	}
	return relPath(filepath.Dir(inc.path), filepath.Dir(s.cfgPath))
}

func (s *scope) pathRelativeFromInclude(params []string) (string, error) {
	inc, err := s.selectedInclude(params)
	if err != nil {
		return "", err
	}
	if inc == nil {
		return ".", nil
	}
	return relPath(filepath.Dir(s.cfgPath), filepath.Dir(inc.path))
}

func (s *scope) parentTerragruntDir(params []string) (string, error) {
	rel, err := s.pathRelativeFromInclude(params)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(filepath.Join(filepath.Dir(s.cfgPath), filepath.FromSlash(rel))), nil
}

// relPath returns the path of target relative to base, with slashes.
func relPath(base, target string) (string, error) {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return "", errors.E(err, "making %s relative to %s", target, base)
	}
	return filepath.ToSlash(rel), nil
}

// repoRoot returns the root of the repository that the current configuration
// is in. No git process is run for it.
func (s *scope) repoRoot() (string, error) {
	start := filepath.Dir(s.cfgPath)
	if root, ok := s.run.x.repoRoots.Load(start); ok {
		return rootOrError(root.(string), start)
	}
	root := ""
	for dir := start; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			root = filepath.ToSlash(dir)
			break
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	s.run.x.repoRoots.Store(start, root)
	return rootOrError(root, start)
}

func rootOrError(root, dir string) (string, error) {
	if root == "" {
		return "", errors.E("%s is not in a git repository", dir)
	}
	return root, nil
}

// getEnvFunc returns the function get_env. It fails on a variable that is
// not set and has no default, as Terragrunt does, so that try catches it.
func (s *scope) getEnvFunc() function.Function {
	return function.New(&function.Spec{
		VarParam: knownParam,
		Type:     function.StaticReturnType(cty.String),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			params, err := stringParams(args)
			if err != nil {
				return cty.UnknownVal(cty.String), err
			}
			if len(params) < 1 || len(params) > 2 {
				return cty.UnknownVal(cty.String),
					errors.E("get_env expects 1 or 2 arguments but got %d", len(params))
			}
			val, ok := s.run.lookupEnv(params[0])
			switch {
			case ok:
				return cty.StringVal(val), nil
			case len(params) == 2:
				return cty.StringVal(params[1]), nil
			}
			return cty.UnknownVal(cty.String),
				errors.E("required environment variable %s is not set", params[0])
		},
	})
}

// readTerragruntConfigFunc returns the function read_terragrunt_config.
func (s *scope) readTerragruntConfigFunc() function.Function {
	return function.New(&function.Spec{
		VarParam: anyParam,
		Type:     function.StaticReturnType(cty.DynamicPseudoType),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			if len(args) == 0 || len(args) > 2 {
				return cty.DynamicVal,
					errors.E("read_terragrunt_config expects 1 or 2 arguments but got %d", len(args))
			}
			path, ok := asString(args[0])
			if !ok {
				return cty.DynamicVal, function.NewArgErrorf(0, "a string is expected")
			}
			target := s.readPath(funcReadTerragruntConfig, path)
			if !fileExists(target) {
				if len(args) == 2 {
					return args[1], nil
				}
				return cty.DynamicVal, errors.E("the Terragrunt configuration %s does not exist", target)
			}
			val, reasons, err := s.run.readConfig(target).value()
			if err != nil {
				return cty.DynamicVal, err
			}
			for _, reason := range reasons {
				s.run.reason("%s", reason)
			}
			return val, nil
		},
	})
}

// readTfvarsFile implements the function read_tfvars_file, which returns the
// variables of a file as JSON.
func (s *scope) readTfvarsFile(params []string) (string, error) {
	if len(params) != 1 {
		return "", errors.E("read_tfvars_file expects 1 argument but got %d", len(params))
	}
	path := s.readPath(funcReadTfvarsFile, params[0])
	src, err := os.ReadFile(path)
	if err != nil {
		return "", errors.E(err, "reading the var file %s", path)
	}
	if strings.HasSuffix(path, "json") {
		var vars map[string]any
		if err := json.Unmarshal(src, &vars); err != nil {
			return "", errors.E(err, "the var file %s is not valid JSON", path)
		}
		return string(src), nil
	}

	parsed, diags := hclsyntax.ParseConfig(src, path, hcl.InitialPos)
	if diags.HasErrors() {
		return "", errors.E(diags, "parsing the var file %s", path)
	}
	attrs, diags := parsed.Body.JustAttributes()
	if diags.HasErrors() {
		return "", errors.E(diags, "parsing the var file %s", path)
	}
	vars := map[string]cty.Value{}
	for name, attr := range attrs {
		val, diags := attr.Expr.Value(nil)
		if diags.HasErrors() {
			return "", errors.E(diags, "evaluating %s of the var file %s", name, path)
		}
		vars[name] = val
	}
	obj := cty.ObjectVal(vars)
	out, err := ctyjson.Marshal(obj, obj.Type())
	if err != nil {
		return "", errors.E(err, "encoding the var file %s", path)
	}
	return string(out), nil
}

// deepMergeFunc returns the function deep_merge, which merges maps and the
// maps and lists in them.
func deepMergeFunc() function.Function {
	return function.New(&function.Spec{
		VarParam: knownParam,
		Type:     function.StaticReturnType(cty.DynamicPseudoType),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			merged := cty.EmptyObjectVal
			for i, arg := range args {
				if arg.IsNull() {
					continue
				}
				if !arg.IsWhollyKnown() {
					return cty.DynamicVal, nil
				}
				if !arg.Type().IsObjectType() && !arg.Type().IsMapType() {
					return cty.DynamicVal, function.NewArgErrorf(i, "a map is expected")
				}
				merged = deepMerge(merged, arg)
			}
			return merged, nil
		},
	})
}

func deepMerge(base, override cty.Value) cty.Value {
	baseType, overrideType := base.Type(), override.Type()
	switch {
	case base.IsNull() || override.IsNull():
		return override
	case isMapLike(baseType) && isMapLike(overrideType):
		vals := base.AsValueMap()
		if vals == nil {
			vals = map[string]cty.Value{}
		}
		for key, val := range override.AsValueMap() {
			if existing, ok := vals[key]; ok {
				val = deepMerge(existing, val)
			}
			vals[key] = val
		}
		return cty.ObjectVal(vals)
	case isListLike(baseType) && isListLike(overrideType):
		return cty.TupleVal(append(base.AsValueSlice(), override.AsValueSlice()...))
	}
	return override
}

func isMapLike(ty cty.Type) bool {
	return ty.IsObjectType() || ty.IsMapType()
}

func isListLike(ty cty.Type) bool {
	return ty.IsTupleType() || ty.IsListType()
}
