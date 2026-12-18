// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/test/sandbox"
	"github.com/terramate-io/terramate/tg"
)

// unsupportedValue is a value that change detection does not support yet,
// and what the error names as unsupported.
type unsupportedValue struct {
	// expr is an expression of a string that uses the value.
	expr string
	// name is what the error names.
	name string
}

// unsupportedValues are the values that change detection does not support
// yet. The configurations that use them have the dependency block d.
var unsupportedValues = []unsupportedValue{
	{expr: `get_terraform_command()`, name: "get_terraform_command()"},
	{expr: `join("", get_terraform_cli_args())`, name: "get_terraform_cli_args()"},
	{expr: `get_working_dir()`, name: "get_working_dir()"},
	{expr: `dependency.d.outputs.name`, name: "dependency.d.outputs"},
	{expr: `length(get_default_retryable_errors())`, name: "get_default_retryable_errors()"},
	{expr: `join("", get_terraform_commands_that_need_vars())`, name: "get_terraform_commands_that_need_vars()"},
	{expr: `join("", get_terraform_commands_that_need_locking())`, name: "get_terraform_commands_that_need_locking()"},
	{expr: `join("", get_terraform_commands_that_need_input())`, name: "get_terraform_commands_that_need_input()"},
	{
		expr: `join("", get_terraform_commands_that_need_parallelism())`,
		name: "get_terraform_commands_that_need_parallelism()",
	},
	{expr: `sops_decrypt_file("secrets.yaml")`, name: "sops_decrypt_file()"},
	{expr: `timestamp()`, name: "timestamp()"},
	{expr: `uuid()`, name: "uuid()"},
	{expr: `bcrypt("secret")`, name: "bcrypt()"},
	{expr: `abspath("../mod")`, name: "abspath()"},
	{expr: `abspath("/mod")`, name: "abspath()"},
	{expr: `core::uuid()`, name: "uuid()"},
	{expr: `core::abspath("../mod")`, name: "abspath()"},
	{expr: `run_cmd("echo", "x")`, name: "run_cmd()"},
	{expr: `run_cmd("--terragrunt-quiet", "echo", "x")`, name: "run_cmd()"},
}

// unsupportedDependency is the dependency block d of the configurations that
// use the unsupported values.
const unsupportedDependency = `
dependency "d" {
  config_path = "../dep"
}
`

// A fact that uses a value that change detection does not support yet is an
// error that names the value and the fact, and asks for an issue: a source
// fails the load, a read path is a read that cannot be determined, which
// fails change detection.
func TestExtractorFailsOnUnsupportedValuesInFacts(t *testing.T) {
	t.Parallel()

	for _, val := range unsupportedValues {
		t.Run("source with "+val.expr, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				`f:dep/terragrunt.hcl:` + prjSource,
				`f:mod/terragrunt.hcl:terraform {
  source = "https://some.etc/${` + val.expr + `}"
}
` + unsupportedDependency,
			})
			_, _, err := tg.LoadModule(s.RootDir(), project.NewPath("/mod"), "terragrunt.hcl", false)
			assert.IsError(t, err, errors.E(tg.ErrParsing))
			want := unsupported(val.name, "terraform.source")
			assert.IsTrue(t, err != nil && strings.Contains(err.Error(), "/mod/terragrunt.hcl:2,12-") &&
				strings.Contains(err.Error(), want), "want an error at the source that tells %q, got %v", want, err)
		})
		for _, block := range []string{"locals", "inputs ="} {
			t.Run("read path of "+block+" with "+val.expr, func(t *testing.T) {
				t.Parallel()
				s := sandbox.NoGit(t, true)
				s.BuildTree([]string{
					`f:dep/terragrunt.hcl:` + prjSource,
					`f:mod/terragrunt.hcl:` + prjSource + unsupportedDependency + block + ` {
  doc = file("${` + val.expr + `}.txt")
}
`,
				})
				mod, ok, err := tg.LoadModule(s.RootDir(), project.NewPath("/mod"), "terragrunt.hcl", false)
				assert.NoError(t, err)
				assert.IsTrue(t, ok, "the configuration is a module")
				assert.EqualInts(t, 1, len(mod.UndeterminedReads), "undetermined reads: %+v", mod.UndeterminedReads)
				assert.EqualStrings(t, unsupportedRead(val.name), mod.UndeterminedReads[0].Reason)
				assert.EqualInts(t, 9, mod.UndeterminedReads[0].Range.Start.Line)
			})
		}
	}
}

// A value that change detection does not support yet is no error where no
// fact uses it: in a value of the locals or the inputs, in the hooks, in
// extra_arguments other than the var files, or in skip. Terramate does not
// evaluate them.
func TestExtractorAcceptsUnsupportedValuesOutsideOfFacts(t *testing.T) {
	t.Parallel()

	for _, val := range unsupportedValues {
		t.Run(val.expr, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				`f:dep/terragrunt.hcl:` + prjSource,
				`f:mod/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  before_hook "before" {
    commands = [` + val.expr + `]
    execute  = ["echo", ` + val.expr + `]
  }

  extra_arguments "args" {
    commands  = get_terraform_commands_that_need_vars()
    arguments = ["-var", "value=${` + val.expr + `}"]
    env_vars  = { VALUE = ` + val.expr + ` }
  }
}
` + unsupportedDependency + `
locals {
  value = ` + val.expr + `
}

skip = ` + val.expr + ` == ""

inputs = {
  value = ` + val.expr + `
  local = local.value
}
`,
			})
			mod, ok, err := tg.LoadModule(s.RootDir(), project.NewPath("/mod"), "terragrunt.hcl", false)
			assert.NoError(t, err)
			assert.IsTrue(t, ok, "the configuration is a module")
			assert.EqualStrings(t, "https://some.etc/prj", mod.Source)
			assert.EqualInts(t, 0, len(mod.UndeterminedReads), "undetermined reads: %+v", mod.UndeterminedReads)
		})
	}
}

// A function that change detection does not support yet takes the arguments
// that Terragrunt accepts: a call that Terragrunt rejects fails the load, as
// it fails Terragrunt, also in the namespace core:: and in a template. A
// call with arguments that Terragrunt accepts is no error, and neither is a
// call whose error try catches.
func TestExtractorFailsOnUnsupportedCallsThatTerragruntRejects(t *testing.T) {
	t.Parallel()

	const tooMany = "Too many function arguments"
	const notEnough = "Not enough function arguments"
	for _, tc := range []struct {
		expr    string
		wantErr string
	}{
		{expr: `timestamp(1)`, wantErr: tooMany},
		{expr: `core::timestamp(1)`, wantErr: tooMany},
		{expr: `uuid("x")`, wantErr: tooMany},
		{expr: `bcrypt()`, wantErr: notEnough},
		{expr: `bcrypt("x", 10, 1)`, wantErr: "bcrypt expects at most 2 argument(s)"},
		{expr: `abspath()`, wantErr: notEnough},
		{expr: `run_cmd()`, wantErr: "run_cmd expects at least 1 argument(s)"},
		{expr: `get_terraform_command("x")`, wantErr: tooMany},
		{expr: `get_default_retryable_errors("x")`, wantErr: tooMany},
		{expr: `templatestring("$${timestamp(1)}", {})`, wantErr: tooMany},
		{expr: `timestamp()`},
		{expr: `core::timestamp()`},
		{expr: `uuid()`},
		{expr: `bcrypt("x")`},
		{expr: `bcrypt("x", 10)`},
		{expr: `abspath(".")`},
		{expr: `run_cmd("echo", "x")`},
		{expr: `run_cmd("--terragrunt-quiet", "echo")`},
		{expr: `get_terraform_command()`},
		{expr: `get_default_retryable_errors()`},
		{expr: `templatestring("$${timestamp()}", {})`},
		{expr: `try(run_cmd(), "x")`},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				`f:mod/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"
}

locals {
  value = ` + tc.expr + `
}
`,
			})
			mod, ok, err := tg.LoadModule(s.RootDir(), project.NewPath("/mod"), "terragrunt.hcl", false)
			if tc.wantErr != "" {
				assertErrorContains(t, err, tc.wantErr)
				return
			}
			assert.NoError(t, err)
			assert.IsTrue(t, ok, "the configuration is a module")
			assert.EqualStrings(t, "https://some.etc/prj", mod.Source)
		})
	}
}

// mark_glob_as_read is an error wherever a configuration that a module loads
// calls it, also where Terragrunt does not evaluate the call: the files that
// it marks as read are not tracked yet. In a fact, the fact fails. In the
// inputs of a configuration, it is ignored, as v0.17.4 ignored the inputs:
// it is no error and marks no file as read.
func TestExtractorFailsOnMarkGlobAsReadAnywhere(t *testing.T) {
	t.Parallel()

	const call = `mark_glob_as_read("${get_terragrunt_dir()}/*.yaml")`
	for _, tc := range []struct {
		name   string
		layout []string
		// wantLines are the lines of mod/terragrunt.hcl, or of the file
		// in wantFile, with an undetermined read.
		wantLines []int
		wantFile  string
		wantErr   string
	}{
		{
			name: "source",
			layout: []string{`f:mod/terragrunt.hcl:terraform {
  source = "https://some.etc/${join("", ` + call + `)}"
}
`},
			wantErr: unsupported("mark_glob_as_read()", "terraform.source"),
		},
		{
			name: "unused local",
			layout: []string{`f:mod/terragrunt.hcl:` + prjSource + `
locals {
  files = ` + call + `
}
`},
			wantLines: []int{6},
		},
		{
			name: "hooks, extra_arguments and skip, but not inputs",
			layout: []string{`f:mod/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  before_hook "before" {
    commands = ["plan"]
    execute  = ` + call + `
  }

  extra_arguments "args" {
    commands  = ["plan"]
    arguments = ` + call + `
  }
}

skip = length(` + call + `) == 0

inputs = {
  files = ` + call + `
}
`},
			wantLines: []int{6, 11, 15},
		},
		{
			name: "inputs",
			layout: []string{`f:mod/terragrunt.hcl:` + prjSource + `
inputs = {
  files = ` + call + `
  first = try(` + call + `[0], "")
}
`},
		},
		{
			name: "inputs of an included file",
			layout: []string{
				`f:root.hcl:inputs = {
  files = ` + call + `
}
`,
				`f:mod/terragrunt.hcl:` + prjSource + `
include "root" {
  path = find_in_parent_folders("root.hcl")
}
`,
			},
		},
		{
			name: "local that inputs uses",
			layout: []string{`f:mod/terragrunt.hcl:` + prjSource + `
locals {
  files = ` + call + `
}

inputs = {
  files = local.files
}
`},
			wantLines: []int{6},
		},
		{
			name: "argument of try that is not evaluated",
			layout: []string{`f:mod/terragrunt.hcl:` + prjSource + `
locals {
  files = try([], ` + call + `)
}
`},
			wantLines: []int{6},
		},
		{
			name: "included file",
			layout: []string{
				`f:root.hcl:locals {
  files = ` + call + `
}
`,
				`f:mod/terragrunt.hcl:` + prjSource + `
include "root" {
  path = find_in_parent_folders("root.hcl")
}
`,
			},
			wantFile:  "root.hcl",
			wantLines: []int{2},
		},
		{
			name: "configuration read with read_terragrunt_config",
			layout: []string{
				`f:other.hcl:locals {
  files = ` + call + `
}
`,
				`f:mod/terragrunt.hcl:` + prjSource + `
locals {
  other = read_terragrunt_config("../other.hcl")
}
`,
			},
			wantFile:  "other.hcl",
			wantLines: []int{2},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree(tc.layout)
			mod, ok, err := tg.LoadModule(s.RootDir(), project.NewPath("/mod"), "terragrunt.hcl", false)
			if tc.wantErr != "" {
				assert.IsTrue(t, err != nil && strings.Contains(err.Error(), tc.wantErr),
					"want an error that tells %q, got %v", tc.wantErr, err)
				return
			}
			assert.NoError(t, err)
			assert.IsTrue(t, ok, "the configuration is a module")
			wantFile := filepath.Join(s.RootDir(), "mod", "terragrunt.hcl")
			if tc.wantFile != "" {
				wantFile = filepath.Join(s.RootDir(), tc.wantFile)
			}
			assert.EqualInts(t, len(tc.wantLines), len(mod.UndeterminedReads),
				"undetermined reads: %+v", mod.UndeterminedReads)
			for i, u := range mod.UndeterminedReads {
				assert.EqualStrings(t, unsupportedGlob, u.Reason)
				assert.EqualStrings(t, wantFile, u.Range.Filename)
				assert.EqualInts(t, tc.wantLines[i], u.Range.Start.Line)
			}
			// The folder of the glob is not marked as read.
			for _, path := range mod.DependsOn {
				assert.IsTrue(t, !path.HasDirPrefix("/mod"), "%s is a change trigger", path)
			}
		})
	}
}

// Terramate never runs the command of run_cmd, wherever the configuration
// calls it: in a fact, in a read path, in a value that no fact needs, or in
// a configuration that it reads, with or without the options of run_cmd,
// which Terragrunt does not pass to the command. Each call runs the spy with
// its own marker file, so that each call that runs leaves its own trace.
func TestExtractorNeverRunsCommands(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	assert.NoError(t, err)
	s := sandbox.NoGit(t, true)
	var markers []string
	// cmd returns a call of run_cmd with the given options that runs the
	// spy with the marker file name.
	cmd := func(name string, opts ...string) string {
		marker := filepath.Join(s.RootDir(), name+".ran")
		markers = append(markers, marker)
		var args []string
		for _, opt := range opts {
			args = append(args, fmt.Sprintf("%q", opt))
		}
		args = append(args, fmt.Sprintf("%q", filepath.ToSlash(exe)), fmt.Sprintf("%q", spyCommand),
			fmt.Sprintf("%q", filepath.ToSlash(marker)), `"prj"`)
		return "run_cmd(" + strings.Join(args, ", ") + ")"
	}
	const (
		quiet       = "--terragrunt-quiet"
		globalCache = "--terragrunt-global-cache"
		noCache     = "--terragrunt-no-cache"
	)
	s.BuildTree([]string{
		`f:dep/terragrunt.hcl:` + prjSource,
		`f:other.hcl:locals {
  name = ` + cmd("other-local") + `
  doc  = file("${` + cmd("other-read", quiet) + `}.txt")
}
`,
		`f:fact/terragrunt.hcl:terraform {
  source = "https://some.etc/${` + cmd("fact") + `}"
}
`,
		`f:dependency/terragrunt.hcl:` + prjSource + `
dependency "d" {
  config_path = "../${` + cmd("dependency", globalCache) + `}"
}
`,
		`f:read/terragrunt.hcl:` + prjSource + `
locals {
  doc   = file("${` + cmd("read-local", noCache) + `}.txt")
  other = read_terragrunt_config("../other.hcl")
}

inputs = {
  doc = file("${` + cmd("read-inputs", quiet, globalCache) + `}.txt")
}
`,
		`f:value/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  before_hook "before" {
    commands = ["plan"]
    execute  = ["echo", ` + cmd("value-hook") + `]
  }
}

locals {
  name = ` + cmd("value-local", globalCache) + `
}

skip = ` + cmd("value-skip") + ` == ""

inputs = {
  name = ` + cmd("value-inputs", globalCache) + `
}
`,
	})

	cases := []struct {
		dir     string
		wantErr string
	}{
		{dir: "/fact", wantErr: unsupported("run_cmd()", "terraform.source")},
		{dir: "/dependency", wantErr: unsupported("run_cmd()", "dependency.d.config_path")},
		{dir: "/read"},
		{dir: "/value"},
	}
	errs := make([]error, len(cases))
	for i, tc := range cases {
		_, _, errs[i] = tg.LoadModule(s.RootDir(), project.NewPath(tc.dir), "terragrunt.hcl", true)
	}
	// Every call that ran is reported.
	report := assert.New(t, assert.Err)
	for _, marker := range markers {
		_, err := os.Stat(marker)
		report.IsTrue(errors.Is(err, os.ErrNotExist), "the command of %s ran: %v",
			strings.TrimSuffix(filepath.Base(marker), ".ran"), err)
	}
	for i, tc := range cases {
		if tc.wantErr != "" {
			assert.IsTrue(t, errs[i] != nil && strings.Contains(errs[i].Error(), tc.wantErr),
				"%s: want an error that tells %q, got %v", tc.dir, tc.wantErr, errs[i])
		} else {
			assert.NoError(t, errs[i], "loading %s", tc.dir)
		}
	}
}

// Creating the stacks of the modules does not need their sources, so a value
// that change detection does not support yet only fails it where the
// dependencies need it. The error does not name change detection.
func TestScanModulesToCreateStacksWithUnsupportedValues(t *testing.T) {
	t.Parallel()

	const (
		depOnA = `
dependency "a" {
  config_path = "../a"
}
`
		openIssue = ". If you need it, please open an issue at https://github.com/terramate-io/terramate/issues " +
			"explaining your use case."
	)
	for _, tc := range []struct {
		name    string
		configB string
		wantErr string
	}{
		{
			name: "source",
			configB: `terraform {
  source = "https://some.etc/${get_terraform_command()}"
}
` + depOnA,
		},
		{
			name: "source from a local",
			configB: `locals {
  cmd = run_cmd("echo", "x")
}

terraform {
  source = "https://some.etc/${local.cmd}"
}
` + depOnA,
		},
		{
			name: "dependency config_path",
			configB: prjSource + `
dependency "a" {
  config_path = "../${get_terraform_command()}"
}
`,
			wantErr: "get_terraform_command() is not yet supported (used in dependency.a.config_path)" + openIssue,
		},
		{
			name: "dependencies paths from a local",
			configB: prjSource + `
locals {
  dir = "${get_working_dir()}/../a"
}

dependencies {
  paths = [local.dir]
}
`,
			wantErr: "get_working_dir() is not yet supported (used in dependencies.paths)" + openIssue,
		},
		{
			name: "include path",
			configB: prjSource + `
include "root" {
  path = "../${uuid()}.hcl"
}
`,
			wantErr: "uuid() is not yet supported (used in include.path)" + openIssue,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				`f:a/terragrunt.hcl:` + prjSource,
				`f:b/terragrunt.hcl:` + tc.configB,
			})
			modules, err := tg.ScanModulesToCreateStacks(s.RootDir(), project.NewPath("/"))
			if tc.wantErr != "" {
				assert.IsTrue(t, err != nil && strings.Contains(err.Error(), tc.wantErr),
					"want an error that tells %q, got %v", tc.wantErr, err)
				assert.IsTrue(t, !strings.Contains(err.Error(), "change detection"),
					"the error names change detection: %v", err)
				return
			}
			assert.NoError(t, err)
			assert.EqualInts(t, 2, len(modules), "modules: %v", modules)
			assert.EqualStrings(t, "/b", modules[1].Path.String())
			assert.EqualStrings(t, "/a", strings.Join(modules[1].After.Strings(), ","))

			// Change detection fails on the source.
			_, err = tg.ScanModules(s.RootDir(), project.NewPath("/"), true)
			want := "is not yet supported in change detection (used in terraform.source)"
			assert.IsTrue(t, err != nil && strings.Contains(err.Error(), want),
				"want an error that tells %q, got %v", want, err)
		})
	}
}
