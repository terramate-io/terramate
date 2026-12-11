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

// The lists of commands that Terragrunt has functions for.
var (
	commandsThatNeedVars        = []string{"apply", "console", "destroy", "import", "plan", "push", "refresh"}
	commandsThatNeedLocking     = []string{"apply", "destroy", "import", "plan", "refresh", "taint", "untaint"}
	commandsThatNeedInput       = []string{"apply", "import", "init", "plan", "refresh"}
	commandsThatNeedParallelism = []string{"apply", "plan", "destroy"}
)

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
	funcs[funcMarkGlobAsRead] = s.tracked(funcMarkGlobAsRead,
		s.unknownFunc(cty.List(cty.String), "Terramate does not expand the pattern of mark_glob_as_read"))
	funcs[funcSopsDecryptFile] = s.tracked(funcSopsDecryptFile,
		s.unknownFunc(cty.String, "Terramate does not decrypt files"))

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
	funcs["get_terraform_commands_that_need_vars"] = stringListFunc(commandsThatNeedVars)
	funcs["get_terraform_commands_that_need_locking"] = stringListFunc(commandsThatNeedLocking)
	funcs["get_terraform_commands_that_need_input"] = stringListFunc(commandsThatNeedInput)
	funcs["get_terraform_commands_that_need_parallelism"] = stringListFunc(commandsThatNeedParallelism)
	funcs[funcGetDefaultRetryableErrors] = s.defaultRetryableErrorsFunc()
	funcs["deep_merge"] = deepMergeFunc()
	funcs["constraint_check"] = constraintCheckFunc()
	funcs["base64gzip_compat"] = tofu["base64gzip"]

	// Environment.
	funcs["get_env"] = s.getEnvFunc()
	funcs["run_cmd"] = s.runCmdFunc()

	// The command line of Terragrunt. Terragrunt returns the command that it
	// runs, such as plan, apply or render, and never an empty one. Unless
	// the caller tells the command line, Terramate does not know which one
	// runs.
	if cl := s.run.env.CommandLine; cl != nil {
		funcs["get_terraform_command"] = stringFunc(func([]string) (string, error) {
			return cl.Command, nil
		})
		funcs["get_terraform_cli_args"] = stringListFunc(cl.Args)
		funcs["get_terragrunt_source_cli_flag"] = stringFunc(func([]string) (string, error) {
			return cl.SourceFlag, nil
		})
	} else {
		funcs["get_terraform_command"] = s.unknownFunc(cty.String,
			"the command that Terragrunt runs is only known when Terragrunt runs")
		funcs["get_terraform_cli_args"] = s.unknownFunc(cty.List(cty.String),
			"the arguments of the command that Terragrunt runs are only known when Terragrunt runs")
		// The --source flag, which the environment sets as it redirects
		// the source of the module.
		funcs["get_terragrunt_source_cli_flag"] = stringFunc(func([]string) (string, error) {
			return s.run.firstEnv(envSource, envSourceDeprecated), nil
		})
	}
	funcs["get_working_dir"] = s.unknownFunc(cty.String,
		"the working directory of Terragrunt is only known when Terragrunt runs")

	// The identity in the cloud. Terramate makes no calls to a cloud.
	for _, name := range []string{
		"get_aws_account_id",
		"get_aws_account_alias",
		"get_aws_caller_identity_arn",
		"get_aws_caller_identity_user_id",
	} {
		funcs[name] = s.unknownFunc(cty.String, "Terramate does not call AWS for "+name)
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

// stringListFunc returns a function that takes no arguments and returns the
// given strings.
func stringListFunc(strs []string) function.Function {
	vals := make([]cty.Value, len(strs))
	for i, str := range strs {
		vals[i] = cty.StringVal(str)
	}
	res := cty.ListValEmpty(cty.String)
	if len(vals) > 0 {
		res = cty.ListVal(vals)
	}
	return function.New(&function.Spec{
		Type: function.StaticReturnType(cty.List(cty.String)),
		Impl: func([]cty.Value, cty.Type) (cty.Value, error) {
			return res, nil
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

// reasonNoCommand is why the output of a command is not known in the sweep.
const reasonNoCommand = "Terramate does not run commands that no fact needs"

// runCmdFunc returns the function run_cmd. The output of the command is not
// printed. In the sweep, a command is only run for a read whose path needs
// its output: otherwise the output is the one of the same command that the
// facts ran with cache, or else it is not known. A command without cache
// runs once for each evaluation of the expression of the read.
func (s *scope) runCmdFunc() function.Function {
	return function.New(&function.Spec{
		VarParam: knownParam,
		Type:     function.StaticReturnType(cty.String),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			params, err := stringParams(args)
			if err != nil {
				return cty.UnknownVal(cty.String), err
			}
			out, known, err := s.runCmd(params)
			switch {
			case err != nil:
				return cty.UnknownVal(cty.String), err
			case !known:
				s.run.reason("%s", reasonNoCommand)
				return cty.UnknownVal(cty.String), nil
			}
			return cty.StringVal(out), nil
		},
	})
}

// runCmd runs the command of run_cmd and returns its output. It tells if the
// output is known, which it is not for a command that the sweep does not
// run.
func (s *scope) runCmd(params []string) (string, bool, error) {
	var noCache, globalCache bool
	for len(params) > 0 {
		switch params[0] {
		case "--terragrunt-quiet":
		case "--terragrunt-global-cache":
			globalCache = true
		case "--terragrunt-no-cache":
			noCache = true
		default:
			if noCache && globalCache {
				// Before Terragrunt 0.91, --terragrunt-no-cache is not an
				// option, and is run as the command, which fails as well.
				return "", true, errors.E("the --terragrunt-global-cache and --terragrunt-no-cache " +
					"options of run_cmd cannot be used together")
			}
			dir := filepath.Dir(s.cfgPath)
			key := cmdKey(dir, params, globalCache)
			if s.run.sweeping && !s.run.sweepCommands {
				// A command without cache may give another output each
				// time, so the output of the facts is not reused.
				res, ok := s.run.cmdResults[key]
				if !ok || noCache {
					return "", false, nil
				}
				return res.out, true, res.err
			}
			if noCache && s.run.replayCommands {
				res, ok := s.run.rootCmdResults[key]
				return res.out, ok, res.err
			}
			s.run.runsCommands = true
			out, err := s.run.x.cmds.run(dir, params, s.run.env.Vars, noCache, globalCache)
			switch {
			case !noCache:
				// Terragrunt keeps no output of a command without cache:
				// the same command with cache runs again.
				s.run.cmdResults[key] = cmdResult{out: out, err: err}
			case s.run.rootCmdResults != nil:
				s.run.rootCmdResults[key] = cmdResult{out: out, err: err}
			}
			return out, true, err
		}
		params = params[1:]
	}
	return "", true, errors.E("run_cmd expects a command")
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
