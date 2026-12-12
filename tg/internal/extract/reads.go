// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/mitchellh/go-homedir"
	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	"github.com/zclconf/go-cty/cty/function"
)

// corePrefix is the namespace that the OpenTofu functions are also
// available in.
const corePrefix = "core::"

// The functions of Terragrunt that read or locate files.
const (
	funcFindInParentFolders  = "find_in_parent_folders"
	funcReadTerragruntConfig = "read_terragrunt_config"
	funcReadTfvarsFile       = "read_tfvars_file"
	funcSopsDecryptFile      = "sops_decrypt_file"
	funcMarkAsRead           = "mark_as_read"
	funcMarkGlobAsRead       = "mark_glob_as_read"
)

// The OpenTofu functions that catch the errors of their arguments.
const (
	funcTry = "try"
	funcCan = "can"
)

// funcFileset is the OpenTofu function that reads the files that a pattern
// selects below a path.
const funcFileset = "fileset"

// funcPathexpand is the OpenTofu function that expands ~ in a path.
const funcPathexpand = "pathexpand"

// globBoundaryFlag is the option of mark_glob_as_read that sets the
// directory that the pattern must stay in.
const globBoundaryFlag = "--terragrunt-boundary"

// tofuReadFuncs are the OpenTofu functions that read files. The path is
// their first argument. fileset joins its second argument to it.
var tofuReadFuncs = []string{
	"file",
	"filebase64",
	"filebase64sha256",
	"filebase64sha512",
	"fileexists",
	"filemd5",
	funcFileset,
	"filesha1",
	"filesha256",
	"filesha512",
	"templatefile",
}

// trackedFuncs are the functions that read or locate files, with the number
// of leading arguments that the path depends on.
var trackedFuncs = func() map[string]int {
	funcs := map[string]int{
		funcFindInParentFolders:  1,
		funcReadTerragruntConfig: 1,
		funcReadTfvarsFile:       1,
		funcSopsDecryptFile:      1,
		funcMarkAsRead:           1,
		funcMarkGlobAsRead:       3,
	}
	for _, name := range tofuReadFuncs {
		funcs[name] = 1
	}
	// The pattern is joined to the path, so it can lead out of the path.
	funcs[funcFileset] = 2
	return funcs
}()

// pathArgs returns the number of leading arguments that the path of the
// function with the given name depends on. It is 0 for a function that does
// not read or locate files.
func pathArgs(name string) int {
	return trackedFuncs[strings.TrimPrefix(name, corePrefix)]
}

// isTrackedFunc tells if the function reads or locates files.
func isTrackedFunc(name string) bool {
	return pathArgs(name) > 0
}

// isReadingFunc tells if the function reads the file at the path that it is
// given.
func isReadingFunc(name string) bool {
	return isTrackedFunc(name) && name != funcFindInParentFolders
}

// record records the path that the reading function with the given name is
// called with. It returns false if the path is not known.
func (s *scope) record(name string, args []cty.Value) bool {
	name = strings.TrimPrefix(name, corePrefix)
	for i := 0; i < len(args) && i < pathArgs(name); i++ {
		if !args[i].IsKnown() {
			return false
		}
	}
	if name == funcMarkGlobAsRead {
		if pattern, ok := globPattern(args); ok {
			s.run.read(globDir(resolvePath(filepath.Dir(s.cfgPath), pattern)))
		}
		return true
	}
	if len(args) == 0 {
		return true
	}
	path, ok := asString(args[0])
	if !ok {
		return true
	}
	target := s.readPath(name, path)
	if name == funcFileset && len(args) > 1 {
		if pattern, ok := asString(args[1]); ok {
			target = globDir(filepath.Join(target, pattern))
		}
	}
	s.run.read(target)
	if name == funcReadTerragruntConfig {
		// A file that is looked for before the configuration file is read
		// instead of it once it exists.
		if dir := resolvePath(filepath.Dir(s.cfgPath), path); isDir(dir) {
			for _, lookedAt := range configLookup(dir) {
				s.run.read(lookedAt)
			}
		}
		s.run.readConfig(target)
	}
	return true
}

// readPath returns the file that the reading function with the given name
// reads when it is called with path.
func (s *scope) readPath(name, path string) string {
	switch name {
	case funcReadTerragruntConfig:
		target := resolvePath(filepath.Dir(s.cfgPath), path)
		if isDir(target) {
			target = defaultConfigPath(target)
		}
		return target
	case funcReadTfvarsFile, funcSopsDecryptFile, funcMarkAsRead:
		return resolvePath(filepath.Dir(s.cfgPath), path)
	}
	if expandsHome(name) {
		if expanded, err := s.run.expandHome(path); err == nil {
			path = expanded
		}
	}
	return resolvePath(filepath.Dir(s.file.path), path)
}

// expandsHome tells if the reading function with the given name expands ~
// in its path. The OpenTofu functions do, except fileset.
func expandsHome(name string) bool {
	return name != funcFileset && slices.Contains(tofuReadFuncs, name)
}

// expandHome replaces a leading ~ of path with the home directory, as
// OpenTofu does. OpenTofu takes the home directory from the environment of
// Terragrunt, which can differ from the one of the process.
func (r *run) expandHome(path string) (string, error) {
	if path == "" || path[0] != '~' {
		return path, nil
	}
	if len(path) > 1 && path[1] != '/' && path[1] != '\\' {
		return "", errors.E("cannot expand user-specific home dir")
	}
	home, err := r.homeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, path[1:]), nil
}

// homeDir returns the home directory, from the environment variables that
// OpenTofu takes it from, in their order. Without them, it is the home
// directory of the user.
func (r *run) homeDir() (string, error) {
	vars := [][]string{{"HOME"}}
	if runtime.GOOS == "windows" {
		vars = append(vars, []string{"USERPROFILE"}, []string{"HOMEDRIVE", "HOMEPATH"})
	}
	for _, names := range vars {
		var home string
		for _, name := range names {
			val, _ := r.lookupEnv(name)
			if val == "" {
				home = ""
				break
			}
			home += val
		}
		if home != "" {
			return home, nil
		}
	}
	return homedir.Dir()
}

// pathexpandFunc returns the function pathexpand, which expands ~ with the
// home directory of the environment of Terragrunt.
func (s *scope) pathexpandFunc() function.Function {
	return function.New(&function.Spec{
		Params: []function.Parameter{{Name: "path", Type: cty.String}},
		Type:   function.StaticReturnType(cty.String),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			path, err := s.run.expandHome(args[0].AsString())
			if err != nil {
				return cty.UnknownVal(cty.String), err
			}
			return cty.StringVal(path), nil
		},
	})
}

// tracked wraps the reading function fn, so that the path it is called with
// is recorded, whether or not the call succeeds.
func (s *scope) tracked(name string, fn function.Function) function.Function {
	return function.New(&function.Spec{
		VarParam: anyParam,
		Type: func(args []cty.Value) (cty.Type, error) {
			if !s.record(name, args) {
				s.run.unknownReads++
				return cty.DynamicPseudoType, nil
			}
			return fn.ReturnTypeForValues(args)
		},
		Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
			for i := 0; i < len(args) && i < pathArgs(name); i++ {
				if !args[i].IsKnown() {
					return cty.UnknownVal(retType), nil
				}
			}
			// The OpenTofu function would expand ~ with the home directory
			// of the process.
			if expandsHome(name) && len(args) > 0 {
				args = s.expandHomeArg(args)
			}
			return fn.Call(args)
		},
	})
}

// expandHomeArg returns the arguments with ~ expanded in the path, which is
// the first one. A path that cannot be expanded is left to the function.
func (s *scope) expandHomeArg(args []cty.Value) []cty.Value {
	path, marks := args[0].Unmark()
	if path.IsNull() || path.Type() != cty.String {
		return args
	}
	expanded, err := s.run.expandHome(path.AsString())
	if err != nil || expanded == path.AsString() {
		return args
	}
	args = slices.Clone(args)
	args[0] = cty.StringVal(expanded).WithMarks(marks)
	return args
}

// globPattern returns the pattern that mark_glob_as_read is called with.
func globPattern(args []cty.Value) (string, bool) {
	var params []string
	for _, arg := range args {
		param, ok := asString(arg)
		if !ok {
			return "", false
		}
		params = append(params, param)
	}
	switch {
	case len(params) > 1 && params[0] == globBoundaryFlag:
		params = params[2:]
	case len(params) > 0 && strings.HasPrefix(params[0], globBoundaryFlag+"="):
		params = params[1:]
	}
	if len(params) != 1 {
		return "", false
	}
	return params[0], true
}

// globDir returns the directory that all matches of the glob pattern are in.
func globDir(pattern string) string {
	elems := strings.Split(filepath.ToSlash(pattern), "/")
	for i, elem := range elems {
		if strings.ContainsAny(elem, `*?[{\`) {
			elems = elems[:i]
			break
		}
	}
	dir := filepath.FromSlash(strings.Join(elems, "/"))
	if dir == "" {
		dir = string(filepath.Separator)
	}
	return filepath.Clean(dir)
}

// asString returns the value as a string, if it is known and can be
// converted to one.
func asString(val cty.Value) (string, bool) {
	if !val.IsKnown() || val.IsNull() {
		return "", false
	}
	val, _ = val.Unmark()
	str, err := convert.Convert(val, cty.String)
	if err != nil || !str.IsKnown() || str.IsNull() {
		return "", false
	}
	return str.AsString(), true
}
