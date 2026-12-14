// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg_test

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/printer"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/test/sandbox"
	"github.com/terramate-io/terramate/tg"
)

// spyCommand is the first argument that makes the test binary act as a
// command that a configuration runs with run_cmd.
const spyCommand = "tg-test-spy"

// countSpyCommand is the first argument that makes the test binary act as a
// command that appends a line to the file named by its second argument and
// prints its last argument, so that the lines count its runs.
const countSpyCommand = "tg-test-count-spy"

// rewriteSpyCommand is the first argument that makes the test binary act as
// a command that appends a comment to the file named by its second argument,
// so that the file changes each time it runs, and prints the path of the
// file.
const rewriteSpyCommand = "tg-test-rewrite-spy"

// envSpyCommand is the first argument that makes the test binary act as a
// command that prints the environment variable named by its second argument.
const envSpyCommand = "tg-test-env-spy"

// unsetEnvVar is an environment variable that is never set.
const unsetEnvVar = "TM_TEST_TG_EXTRACTOR_UNSET"

func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == spyCommand {
		// The spy leaves a marker file and prints its last argument.
		if err := os.WriteFile(os.Args[2], nil, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(os.Args[3])
		os.Exit(0)
	}
	if len(os.Args) == 4 && os.Args[1] == countSpyCommand {
		f, err := os.OpenFile(os.Args[2], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			_, err = fmt.Fprintln(f, "ran")
			if closeErr := f.Close(); err == nil {
				err = closeErr
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(os.Args[3])
		os.Exit(0)
	}
	if len(os.Args) == 3 && os.Args[1] == rewriteSpyCommand {
		f, err := os.OpenFile(os.Args[2], os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, err = fmt.Fprintln(f, "# rewritten")
			if closeErr := f.Close(); err == nil {
				err = closeErr
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(os.Args[2])
		os.Exit(0)
	}
	if len(os.Args) == 3 && os.Args[1] == envSpyCommand {
		fmt.Println(os.Getenv(os.Args[2]))
		os.Exit(0)
	}
	// The feature flags and the sources of the environment would change
	// what the tests extract. TestExtractorTakesFeatureFlagsFromTheEnvironment
	// and TestExtractorRedirectsTheSourceInTheEnvironment set them.
	for _, env := range []string{
		"TG_FEATURE", "TERRAGRUNT_FEATURE",
		"TG_SOURCE", "TERRAGRUNT_SOURCE", "TG_SOURCE_MAP", "TERRAGRUNT_SOURCE_MAP",
	} {
		if err := os.Unsetenv(env); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	if err := isolateFromAWS(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

const prjSource = `terraform {
  source = "https://some.etc/prj"
}
`

// reasonAutoincludeDisagree is why the reads of a module are not determined
// when Terragrunt versions disagree on it because of an autoinclude file.
const reasonAutoincludeDisagree = "Terragrunt versions disagree on this configuration: " +
	"Terragrunt 1.1.0 and later merge the autoinclude file terragrunt.autoinclude.hcl, " +
	"older versions ignore it"

// module returns the module that a configuration with only prjSource is.
func module(dir string) *tg.Module {
	return &tg.Module{
		Path:       project.NewPath(dir),
		Source:     "https://some.etc/prj",
		ConfigFile: project.NewPath(dir).Join("terragrunt.hcl"),
	}
}

func paths(strs ...string) project.Paths {
	var res project.Paths
	for _, str := range strs {
		res = append(res, project.NewPath(str))
	}
	return res
}

// extractorTestcases are the cases that the Terragrunt library, which
// Terramate embedded before, failed or answered differently.
func extractorTestcases() []testcase {
	return []testcase{
		{
			name:       "dependency block orders the module when dependencies are not tracked",
			ignoreDeps: true,
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = "../b"
}
`,
				`f:b/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/a"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/a/terragrunt.hcl"),
						After:            paths("/b"),
						DependencyBlocks: paths("/b"),
					},
					module("/b"),
				},
			},
		},
		{
			name: "disabled dependency block",
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = "../b"
  enabled     = false
}
`,
				`f:b/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{module("/a"), module("/b")},
			},
		},
		{
			name: "modules with a dependency cycle",
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
dependencies {
  paths = ["../b"]
}
`,
				`f:b/terragrunt.hcl:` + prjSource + `
dependency "a" {
  config_path = "../a"
}
`,
			},
			want: want{
				err: errors.E(tg.ErrDependencyCycle),
			},
		},
		{
			name: "modules with a dependency cycle through their config files",
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = "../b/terragrunt.hcl"
}
`,
				`f:b/terragrunt.hcl:` + prjSource + `
dependency "a" {
  config_path = "../a/terragrunt.hcl"
}
`,
			},
			want: want{
				err: errors.E(tg.ErrDependencyCycle),
			},
		},
		{
			name: "module passing a var file found in a parent folder depends on it",
			layout: []string{
				`f:common.tfvars:hello = "world"`,
				`f:abc/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "common_vars" {
    commands  = ["plan"]
    arguments = ["-var-file=${find_in_parent_folders("common.tfvars")}", "-lock=false"]
  }
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/common.tfvars"),
					},
				},
			},
		},
		{
			name: "module depends on its var files, whether or not they exist",
			layout: []string{
				`f:abc/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../required.tfvars"]
    optional_var_files = ["optional.tfvars"]
  }
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/abc/optional.tfvars", "/required.tfvars"),
					},
				},
			},
		},
		{
			// OpenTofu and Terraform take a flag with one or two dashes, and
			// its value in the same argument or in the next one.
			name: "module depends on the var files of every form of the var-file flag",
			layout: []string{
				`f:abc/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands = ["plan"]
    arguments = [
      "-var-file=a.tfvars",
      "--var-file=b.tfvars",
      "-var-file", "c.tfvars",
      "--var-file", "d.tfvars",
      "-var", "name=e.tfvars",
      "-lock=false",
    ]
  }
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn: paths(
							"/abc/a.tfvars",
							"/abc/b.tfvars",
							"/abc/c.tfvars",
							"/abc/d.tfvars",
						),
					},
				},
			},
		},
		{
			name: "module marking a file as read depends on it",
			layout: []string{
				`f:marker.txt:content`,
				`f:abc/terragrunt.hcl:` + prjSource + `
locals {
  marker = mark_as_read("${get_terragrunt_dir()}/../marker.txt")
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/marker.txt"),
					},
				},
			},
		},
		{
			name: "module marking a glob as read depends on the directory of the glob",
			layout: []string{
				`f:config/app/a.yaml:a: 1`,
				`f:abc/terragrunt.hcl:` + prjSource + `
locals {
  files = mark_glob_as_read("${get_terragrunt_dir()}/../config/**/*.yaml")
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/config"),
					},
				},
			},
		},
		{
			name: "module depends on every file that a reading function is given",
			layout: []string{
				`f:abc/tpl.tftpl:hello ${name}`,
				`f:abc/terragrunt.hcl:` + prjSource + `
locals {
  rendered = templatefile("tpl.tftpl", { name = "world" })
  exists   = fileexists("${get_terragrunt_dir()}/maybe.txt")
  hash     = try(filesha256("../hashed.bin"), "")
}

inputs = {
  manifests = fileset("${get_terragrunt_dir()}/manifests", "*.yaml")
  encoded   = try(filebase64("encoded.bin"), null)
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn: paths(
							"/abc/encoded.bin",
							"/abc/manifests",
							"/abc/maybe.txt",
							"/abc/tpl.tftpl",
							"/hashed.bin",
						),
					},
				},
			},
		},
		{
			// Terragrunt replaces an extra_arguments block of an include
			// with the one of the same name, under a deep merge too, so the
			// var files of the include are not passed.
			name: "extra_arguments that override the ones of a deep merged include",
			layout: []string{
				`f:parent.tfvars:a = 1`,
				`f:app/child.tfvars:b = 2`,
				`f:root.hcl:terraform {
  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_parent_terragrunt_dir()}/parent.tfvars"]
  }
}
`,
				`f:app/terragrunt.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/child.tfvars"]
  }
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/app/child.tfvars", "/root.hcl"),
					},
				},
			},
		},
		{
			// OpenTofu renders a template with its own functions, so the
			// files that a template reads are recorded separately.
			name: "module depends on the files that its templates read",
			layout: []string{
				`f:abc/outer.tftpl:${templatefile("inner.tftpl", {})}-${file("outer.txt")}`,
				`f:abc/inner.tftpl:${file("inner.txt")}`,
				`f:abc/inner.txt:inner`,
				`f:abc/outer.txt:outer`,
				`f:abc/str.tftpl:${file("strread.txt")}`,
				`f:abc/strread.txt:str`,
				`f:abc/loop.tftpl:${file("${n}.txt")}`,
				`f:abc/a.txt:a`,
				`f:abc/b.txt:b`,
				`f:abc/acct.tftpl:${file("fixed.txt")}-${id}`,
				`f:abc/fixed.txt:fixed`,
				`f:abc/terragrunt.hcl:` + prjSource + `
locals {
  str = templatestring(file("str.tftpl"), {})
}

inputs = {
  outer = templatefile("outer.tftpl", {})
  loop  = [for n in ["a", "b"] : templatefile("loop.tftpl", { n = n })]
  acct  = templatefile("acct.tftpl", jsondecode(get_aws_account_id()))
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn: paths(
							"/abc/a.txt",
							"/abc/acct.tftpl",
							"/abc/b.txt",
							"/abc/fixed.txt",
							"/abc/inner.tftpl",
							"/abc/inner.txt",
							"/abc/loop.tftpl",
							"/abc/outer.tftpl",
							"/abc/outer.txt",
							"/abc/str.tftpl",
							"/abc/strread.txt",
						),
					},
				},
			},
		},
		{
			name: "module whose template reads a file whose path is not known",
			layout: []string{
				`f:abc/acct.tftpl:${file("${id}.txt")}`,
				`f:abc/terragrunt.hcl:` + prjSource + `
inputs = {
  acct = templatefile("acct.tftpl", { id = get_working_dir() })
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/abc/acct.tftpl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the working directory of Terragrunt is only known when Terragrunt runs"},
						},
					},
				},
			},
		},
		{
			// fileset joins the path and the pattern, so the pattern can
			// select files below the path, or outside of it.
			name: "module depends on the directory that the path and the pattern of fileset select",
			layout: []string{
				`f:abc/terragrunt.hcl:` + prjSource + `
locals {
  all     = fileset("${get_terragrunt_dir()}/manifests", "**/*.yaml")
  below   = fileset("${get_terragrunt_dir()}/envs", "prod/*.yaml")
  outside = fileset(get_terragrunt_dir(), "../shared/*.yaml")
  one     = fileset(get_terragrunt_dir(), "one.yaml")
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn: paths(
							"/abc/envs/prod",
							"/abc/manifests",
							"/abc/one.yaml",
							"/shared",
						),
					},
				},
			},
		},
		{
			// The pattern can lead out of the path, so the path alone does
			// not tell which files are read.
			name: "module with a fileset pattern that is not known",
			layout: []string{
				`f:abc/terragrunt.hcl:` + prjSource + `
locals {
  files = fileset(get_terragrunt_dir(), "${get_working_dir()}/*.yaml")
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the working directory of Terragrunt is only known when Terragrunt runs"},
						},
					},
				},
			},
		},
		{
			name: "module depends on the files read inside of a for expression",
			layout: []string{
				`f:abc/a.txt:a`,
				`f:abc/b.txt:b`,
				`f:abc/terragrunt.hcl:` + prjSource + `
inputs = {
  docs = [for name in ["a", "b"] : file("${name}.txt")]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/abc/a.txt", "/abc/b.txt"),
					},
				},
			},
		},
		{
			// Terraform takes a source for a local module only if it starts
			// with "./" or "../".
			name: "absolute local source below the module",
			layout: []string{
				`f:abc/modules/app/main.tf:# empty file`,
				`f:abc/terragrunt.hcl:terraform {
  source = "${get_terragrunt_dir()}/modules/app"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "./modules/app",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
					},
				},
			},
		},
		{
			name: "absolute local source that is the module",
			layout: []string{
				`f:abc/main.tf:# empty file`,
				`f:abc/terragrunt.hcl:terraform {
  source = get_terragrunt_dir()
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "./",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
					},
				},
			},
		},
		{
			name: "module depends on the files read through a for variable named like a configuration variable",
			layout: []string{
				`f:abc/a.txt:a`,
				`f:abc/b.txt:b`,
				`f:abc/terragrunt.hcl:` + prjSource + `
locals {
  unused = "c.txt"
}

inputs = {
  docs  = [for local in ["a.txt"] : file(local)]
  other = [for k, include in { b = "b.txt" } : file(include)]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/abc/a.txt", "/abc/b.txt"),
					},
				},
			},
		},
		{
			// The variable of the for expression hides local, so the first
			// argument of try fails and the second one reads the file.
			name: "module depends on the fallback of try whose argument refers to a for variable named like a configuration variable",
			layout: []string{
				`f:abc/fallback.txt:fallback`,
				`f:abc/terragrunt.hcl:` + prjSource + `
locals {
  name = "a"
}

inputs = {
  docs = [for local in [1] : try(local.name, file("fallback.txt"))]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/abc/fallback.txt"),
					},
				},
			},
		},
		{
			name: "module depends on the files that a configuration it reads depends on",
			layout: []string{
				`f:data.txt:data`,
				`f:common.hcl:locals {
  name = "prj"
  data = file("data.txt")

  # The second file is never read, because the first value is fine.
  fallback = try("value", file("fallback.txt"))
}
`,
				`f:abc/terragrunt.hcl:locals {
  common = read_terragrunt_config(find_in_parent_folders("common.hcl"))
}

terraform {
  source = "https://some.etc/${local.common.locals.name}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/common.hcl", "/data.txt"),
					},
				},
			},
		},
		{
			name: "module reading a configuration that does not exist with a default",
			layout: []string{
				`f:abc/terragrunt.hcl:locals {
  common = read_terragrunt_config("../common.hcl", { locals = { name = "prj" } })
}

terraform {
  source = "https://some.etc/${local.common.locals.name}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/common.hcl"),
					},
				},
			},
		},
		{
			// Terragrunt looks for terragrunt.hcl and then for
			// terragrunt.hcl.json. Whichever of them is added changes what
			// the module reads.
			name: "module reading the configuration of a directory that has none depends on both names",
			layout: []string{
				`d:common`,
				`f:abc/terragrunt.hcl:locals {
  common = read_terragrunt_config("../common", { locals = { name = "prj" } })
}

terraform {
  source = "https://some.etc/${local.common.locals.name}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/common/terragrunt.hcl", "/common/terragrunt.hcl.json"),
					},
				},
			},
		},
		{
			// A terragrunt.hcl that is added later is read instead.
			name: "module reading the configuration of a directory in the JSON syntax depends on both names",
			layout: []string{
				`f:common/terragrunt.hcl.json:{
  "locals": {
    "name": "prj"
  }
}
`,
				`f:abc/terragrunt.hcl:locals {
  common = read_terragrunt_config("../common")
}

terraform {
  source = "https://some.etc/${local.common.locals.name}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/common/terragrunt.hcl", "/common/terragrunt.hcl.json"),
					},
				},
			},
		},
		{
			name: "configuration in the JSON syntax",
			layout: []string{
				`f:root.hcl:`,
				`f:a/terragrunt.hcl.json:{
  "include": {
    "root": {
      "path": "${find_in_parent_folders(\"root.hcl\")}"
    }
  },
  "locals": {
    "name": "prj"
  },
  "terraform": {
    "source": "https://some.etc/${local.name}",
    "extra_arguments": {
      "vars": {
        "commands": ["plan"],
        "required_var_files": ["common.tfvars"]
      }
    }
  },
  "dependency": {
    "b": {
      "config_path": "../b"
    }
  },
  "dependencies": {
    "paths": ["../c"]
  },
  "inputs": {
    "vpc": "${dependency.b.outputs.vpc_id}",
    "count": 2,
    "enabled": true
  }
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/a"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/a/terragrunt.hcl.json"),
						After:            paths("/b", "/c"),
						DependencyBlocks: paths("/b"),
						DependsOn:        paths("/a/common.tfvars", "/b", "/root.hcl"),
					},
				},
			},
		},
		{
			name: "configuration in the JSON syntax with an include without label",
			layout: []string{
				`f:root.hcl:` + prjSource,
				`f:a/terragrunt.hcl.json:{
  "include": {
    "path": "../root.hcl"
  }
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/a"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/a/terragrunt.hcl.json"),
						DependsOn:  paths("/root.hcl"),
					},
				},
			},
		},

		// Constructs that some versions of Terragrunt accept and others reject.
		{
			name: "inputs of a dependency",
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = "../b"
}

inputs = {
  name = dependency.b.inputs.name
}
`,
				`f:b/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/a"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/a/terragrunt.hcl"),
						After:            paths("/b"),
						DependencyBlocks: paths("/b"),
						DependsOn:        paths("/b"),
					},
					module("/b"),
				},
			},
		},
		{
			name: "configuration file as the path of a dependency",
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = "../b/terragrunt.hcl"
}
`,
				`f:b/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/a"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/a/terragrunt.hcl"),
						After:            paths("/b"),
						DependencyBlocks: paths("/b"),
						DependsOn:        paths("/b"),
					},
					module("/b"),
				},
			},
		},
		{
			// Terragrunt before 0.99.0 returns 14 errors, 0.99.0 to
			// 1.0.0 returns 15, and later versions return 30.
			name: "read whose path depends on the default retryable errors",
			layout: []string{
				`f:data/14.txt:14`,
				`f:data/15.txt:15`,
				`f:data/30.txt:30`,
				`f:terragrunt.hcl:` + prjSource + `
locals {
  data = file("data/${length(get_default_retryable_errors())}.txt")
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/data/14.txt", "/data/15.txt", "/data/30.txt"),
					},
				},
			},
		},
		{
			name: "source that depends on the default retryable errors",
			layout: []string{
				`f:terragrunt.hcl:terraform {
  source = "https://some.etc/prj${length(get_default_retryable_errors())}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj30",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "Terragrunt versions disagree on this configuration: " +
								"get_default_retryable_errors returns other errors in other versions"},
						},
					},
				},
			},
		},
		{
			name: "attributes and blocks of other versions of Terragrunt",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
skip                          = true
prevent_destroy               = true
retryable_errors              = concat(get_default_retryable_errors(), ["(?s).*my error.*"])
retry_max_attempts            = 3
retry_sleep_interval_sec      = 5
terragrunt_version_constraint = ">= 99.0"
terraform_version_constraint  = "< 0.1"
attribute_of_the_future       = "value"

block_of_the_future "label" {
  attribute = function_of_the_future("value")
}

exclude {
  if      = true
  actions = ["plan"]
}

errors {
  retry "transient" {
    retryable_errors   = [".*transient.*"]
    max_attempts       = 3
    sleep_interval_sec = 5
  }
}
`,
			},
			want: want{
				modules: tg.Modules{module("/")},
			},
		},
		{
			name: "hooks, remote state and generate blocks",
			layout: []string{
				`f:terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  before_hook "before" {
    commands = ["plan"]
    execute  = ["echo", get_terraform_command(), get_working_dir()]
  }

  after_hook "after" {
    commands     = get_terraform_commands_that_need_vars()
    execute      = ["echo", "after"]
    run_on_error = true
  }

  error_hook "error" {
    commands  = ["apply"]
    execute   = ["echo", "error"]
    on_errors = [".*"]
  }
}

remote_state {
  backend = "s3"

  generate = {
    path      = "backend.tf"
    if_exists = "overwrite_terragrunt"
  }

  config = {
    bucket = "state-${get_aws_account_id()}"
    key    = "${path_relative_to_include()}/tofu.tfstate"
  }
}

generate "provider" {
  path      = "provider.tf"
  if_exists = "overwrite_terragrunt"
  contents  = "provider \"aws\" {}"
}
`,
			},
			want: want{
				modules: tg.Modules{module("/")},
			},
		},
		{
			name: "path functions in an included configuration",
			layout: []string{
				`f:root.hcl:terraform {
  source = "https://some.etc/${path_relative_to_include()}"
}

dependencies {
  paths = [
    "${get_parent_terragrunt_dir()}/shared",
    "${get_terragrunt_dir()}/${path_relative_from_include()}/network",
    "${get_original_terragrunt_dir()}/../sibling",
  ]
}
`,
				`f:envs/dev/app/terragrunt.hcl:include {
  path = find_in_parent_folders("root.hcl")
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/envs/dev/app"),
						Source:     "https://some.etc/envs/dev/app",
						ConfigFile: project.NewPath("/envs/dev/app/terragrunt.hcl"),
						After:      paths("/envs/dev/sibling", "/network", "/shared"),
						DependsOn:  paths("/root.hcl"),
					},
				},
			},
		},
		{
			name: "exposed include with deep merge",
			layout: []string{
				`f:root.hcl:locals {
  module = "app"
}

terraform {
  source = "https://some.etc/root"
}

dependency "vpc" {
  config_path = "../vpc"
  enabled     = false
}

dependency "db" {
  config_path = "../db"
}

dependencies {
  paths = ["../shared"]
}
`,
				`f:app/terragrunt.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  expose         = true
  merge_strategy = "deep"
}

terraform {
  source = "https://some.etc/${include.root.locals.module}"
}

dependency "vpc" {
  config_path = "../network"
}

dependencies {
  paths = ["../cache"]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/app",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl"),
						After:            paths("/cache", "/db", "/shared"),
						DependencyBlocks: paths("/db"),
						DependsOn:        paths("/db", "/root.hcl"),
					},
				},
			},
		},
		{
			name: "include with shallow merge replaces the dependency blocks of the same name",
			layout: []string{
				`f:root.hcl:terraform {
  source = "https://some.etc/prj"
}

dependency "vpc" {
  config_path = "../vpc"
  enabled     = false
}

dependency "db" {
  config_path = "../db"
}
`,
				`f:app/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

dependency "vpc" {
  config_path = "../network"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl"),
						After:            paths("/db", "/network"),
						DependencyBlocks: paths("/db", "/network"),
						DependsOn:        paths("/db", "/network", "/root.hcl"),
					},
				},
			},
		},
		{
			name: "include that is not merged",
			layout: []string{
				`f:root.hcl:terraform {
  source = "https://some.etc/root"
}

dependency "db" {
  config_path = "../db"
}
`,
				`f:app/terragrunt.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "no_merge"
}

terraform {
  source = "https://some.etc/prj"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/root.hcl"),
					},
				},
			},
		},
		{
			name: "later include overrides the include before it",
			layout: []string{
				`f:first.hcl:terraform {
  source = "https://some.etc/first"
}
`,
				`f:second.hcl:terraform {
  source = "https://some.etc/second"
}
`,
				`f:app/terragrunt.hcl:include "first" {
  path = "../first.hcl"
}

include "second" {
  path = "../second.hcl"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/second",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/first.hcl", "/second.hcl"),
					},
				},
			},
		},
		{
			name: "feature flag has its default value",
			layout: []string{
				`f:terragrunt.hcl:feature "module" {
  default = "prj"
}

terraform {
  source = "https://some.etc/${feature.module.value}"
}
`,
			},
			want: want{
				modules: tg.Modules{module("/")},
			},
		},

		{
			// As in Terragrunt 1.2, the configuration has the feature
			// flags of the files that it includes, and its own defaults
			// override theirs.
			name: "feature flags of included files",
			layout: []string{
				`f:root.hcl:feature "module" {
  default = "other"
}

feature "prefix" {
  default = "https://some.etc"
}
`,
				`f:app/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

feature "module" {
  default = "prj"
}

terraform {
  source = "${feature.prefix.value}/${feature.module.value}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					func() *tg.Module {
						mod := module("/app")
						mod.DependsOn = paths("/root.hcl")
						return mod
					}(),
				},
			},
		},
		{
			name: "feature flags of an included file that is not merged",
			layout: []string{
				`f:root.hcl:feature "module" {
  default = "other"
}
`,
				`f:app/terragrunt.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "no_merge"
}

terraform {
  source = "https://some.etc/${try(feature.module.value, "prj")}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					func() *tg.Module {
						mod := module("/app")
						mod.DependsOn = paths("/root.hcl")
						return mod
					}(),
				},
			},
		},

		// Values that Terramate cannot know.
		{
			name: "unknown values in expressions that Terramate does not need",
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = "../b"

  mock_outputs = {
    vpc_id = "mock"
  }
}

locals {
  account = get_aws_account_id()
  alias   = get_aws_account_alias()
  arn     = get_aws_caller_identity_arn()
  user    = get_aws_caller_identity_user_id()
  future  = function_of_the_future("value")
}

inputs = {
  unset   = get_env("` + unsetEnvVar + `")
  vpc_id  = dependency.b.outputs.vpc_id
  account = local.account
  unit    = values.name
  dir     = get_working_dir()
}
`,
				`f:b/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/a"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/a/terragrunt.hcl"),
						After:            paths("/b"),
						DependencyBlocks: paths("/b"),
						DependsOn:        paths("/b"),
					},
					module("/b"),
				},
			},
		},
		{
			name: "module reading a file whose path depends on a dependency",
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = "../b"
}

inputs = {
  doc = file("${dependency.b.outputs.dir}/doc.txt")
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/a"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/a/terragrunt.hcl"),
						After:            paths("/b"),
						DependencyBlocks: paths("/b"),
						DependsOn:        paths("/b"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			// An attribute that is null is not set, so the deep merge keeps
			// the value of the included block.
			name: "deep merge keeps a dependency disabled if the module sets enabled to null",
			layout: []string{
				`f:root.hcl:dependency "db" {
  config_path = "../db"
  enabled     = false
}

dependency "cache" {
  config_path = "../cache"
  enabled     = false
}
`,
				`f:app/terragrunt.hcl:` + prjSource + `
include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

dependency "db" {
  config_path = "../db"
  enabled     = null
}

dependency "cache" {
  config_path = "../cache"
  enabled     = true
}
`,
				`f:db/terragrunt.hcl:` + prjSource,
				`f:cache/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl"),
						After:            paths("/cache"),
						DependencyBlocks: paths("/cache"),
						DependsOn:        paths("/cache", "/root.hcl"),
					},
					{
						Path:       project.NewPath("/cache"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/cache/terragrunt.hcl"),
					},
					{
						Path:       project.NewPath("/db"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/db/terragrunt.hcl"),
					},
				},
			},
		},
		{
			name: "module passing a var file whose path is not known",
			layout: []string{
				`f:terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands  = ["plan"]
    arguments = ["-var=account=${get_working_dir()}", "-var-file=${get_working_dir()}.tfvars"]
  }
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the working directory of Terragrunt is only known when Terragrunt runs"},
						},
					},
				},
			},
		},
		{
			name: "module passing a var file in an argument of its own whose path is not known",
			layout: []string{
				`f:terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands  = ["plan"]
    arguments = ["-var-file", "env-${get_working_dir()}.tfvars"]
  }
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the working directory of Terragrunt is only known when Terragrunt runs"},
						},
					},
				},
			},
		},
		{
			// Terragrunt returns the command it runs: plan, apply, render,
			// and so on. Terramate does not know which one, and loads the
			// module with an empty command, as the embedded Terragrunt
			// library did.
			name: "module passing a var file whose path depends on the command of Terragrunt",
			layout: []string{
				`f:terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands  = get_terraform_commands_that_need_vars()
    arguments = ["-var-file=${get_terraform_command()}.tfvars"]
  }
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/.tfvars"),
					},
				},
			},
		},
		{
			// Terramate loads the module with no arguments, as the embedded
			// Terragrunt library did.
			name: "module reading a file whose path depends on the arguments of the command of Terragrunt",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  doc = file("${get_terraform_cli_args()[0]}.txt")
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "Invalid index: The given key does not identify an element in this collection value: the collection has no elements."},
						},
					},
				},
			},
		},
		{
			name: "module decrypting a file depends on it",
			layout: []string{
				`f:abc/terragrunt.hcl:` + prjSource + `
locals {
  secrets = yamldecode(sops_decrypt_file("${get_terragrunt_dir()}/secrets.enc.yaml"))
}

inputs = local.secrets
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/abc/secrets.enc.yaml"),
					},
				},
			},
		},
		{
			// The command line is empty, as the embedded Terragrunt library
			// had it.
			name: "source that depends on the command line",
			layout: []string{
				`f:terragrunt.hcl:terraform {
  source = "../modules//${get_terraform_command()}${join("", get_terraform_cli_args())}${get_terragrunt_source_cli_flag()}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "../modules//",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
					},
				},
			},
		},
		{
			name: "source that depends on a dependency",
			layout: []string{
				`f:terragrunt.hcl:terraform {
  source = "https://some.etc/${dependency.b.outputs.name}"
}

dependency "b" {
  config_path = "../b"
}
`,
			},
			// A source that cannot be determined is an error, as it was
			// for the embedded Terragrunt library.
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "source that depends on an AWS identity without credentials",
			layout: []string{
				`f:terragrunt.hcl:terraform {
  source = "https://some.etc/${get_aws_account_id()}"
}
`,
			},
			// The call to AWS fails, as it does in Terragrunt.
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "source that depends on a function that Terramate does not know",
			layout: []string{
				`f:terragrunt.hcl:terraform {
  source = function_of_the_future("value")
}
`,
			},
			// A source that cannot be determined is an error, as it was
			// for the embedded Terragrunt library.
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			// Terragrunt fails on a variable that is not set and has no
			// default.
			name: "source that depends on an environment variable that is not set",
			layout: []string{
				`f:terragrunt.hcl:locals {
  name = get_env("` + unsetEnvVar + `")
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "dependency whose path is not known",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = "../${get_working_dir()}"
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "dependency that may be disabled",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = "../b"
  enabled     = get_working_dir() == "123"
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "dependencies whose paths are not known",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
dependencies {
  paths = ["../a", "../${get_working_dir()}"]
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "include whose path is not known",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
include "root" {
  path = find_in_parent_folders("does-not-exist.hcl")
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "include of a file that does not exist",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
include "root" {
  path = "does-not-exist.hcl"
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "included configuration that includes another",
			layout: []string{
				`f:top.hcl:`,
				`f:root.hcl:include "top" {
  path = "top.hcl"
}
`,
				`f:app/terragrunt.hcl:` + prjSource + `
include "root" {
  path = "../root.hcl"
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},

		// Attributes that are null are not set.
		{
			name: "dependency block whose enabled is null",
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = "../b"
  enabled     = null
}
`,
				`f:b/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/a"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/a/terragrunt.hcl"),
						After:            paths("/b"),
						DependencyBlocks: paths("/b"),
						DependsOn:        paths("/b"),
					},
					module("/b"),
				},
			},
		},
		{
			// Terragrunt before 1.2.4 loads the unit without the
			// dependency. Since 1.2.4 it rejects the unit.
			name: "dependency block whose config_path is null",
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
locals {
  use = false
}

dependency "b" {
  config_path  = local.use ? "../b" : null
  mock_outputs = { x = 1 }
}
`,
				`f:b/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{module("/a"), module("/b")},
			},
		},
		{
			name:       "dependency block whose config_path is null when dependencies are not tracked",
			ignoreDeps: true,
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = null
}
`,
				`f:b/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{module("/a"), module("/b")},
			},
		},
		{
			// The outputs are not known, as the ones of a dependency
			// that is disabled.
			name: "dependency block whose config_path is null and whose outputs are read",
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = null
}

inputs = {
  x = dependency.b.outputs.x
}
`,
			},
			want: want{
				modules: tg.Modules{module("/a")},
			},
		},
		{
			// Terragrunt fails to deep merge a config_path that is null
			// into the block of the include, and since 1.2.4 rejects a
			// block that sets it to null without disabling itself.
			name: "dependency block whose config_path is null in a deep merge",
			layout: []string{
				`f:root.hcl:dependency "b" {
  config_path = "../b"
  enabled     = false
}
`,
				`f:a/terragrunt.hcl:` + prjSource + `
include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

dependency "b" {
  config_path = null
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "dependency block of an include whose config_path is null and that a deep merge sets",
			layout: []string{
				`f:root.hcl:dependency "b" {
  config_path = null
}
`,
				`f:a/terragrunt.hcl:` + prjSource + `
include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

dependency "b" {
  config_path = "../b"
}
`,
				`f:b/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/a"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/a/terragrunt.hcl"),
						After:            paths("/b"),
						DependencyBlocks: paths("/b"),
						DependsOn:        paths("/b", "/root.hcl"),
					},
					module("/b"),
				},
			},
		},
		{
			name: "source that is null",
			layout: []string{
				`f:a/terragrunt.hcl:terraform {
  source = null
}
`,
				`f:b/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{module("/b")},
			},
		},
		{
			name: "include whose merge strategy and expose are null",
			layout: []string{
				`f:root.hcl:` + prjSource,
				`f:app/terragrunt.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = null
  expose         = null
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/root.hcl"),
					},
				},
			},
		},

		// A configuration that is read is merged with its includes.
		{
			name: "configuration read that has an include",
			layout: []string{
				`f:common.hcl:terraform {
  source = "https://some.etc/common"
}

inputs = {
  region = "eu"
  tags = {
    a = "1"
  }
}
`,
				`f:other/terragrunt.hcl:include "common" {
  path = find_in_parent_folders("common.hcl")
}

inputs = {
  own = "own"
  tags = {
    b = "2"
  }
}
`,
				`f:app/terragrunt.hcl:locals {
  other = read_terragrunt_config("../other/terragrunt.hcl")
}

terraform {
  source = "${local.other.terraform.source}/${local.other.inputs.region}-${local.other.inputs.own}-${join("", keys(local.other.inputs.tags))}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/common/eu-own-b",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/common.hcl", "/other/terragrunt.hcl"),
					},
					{
						Path:       project.NewPath("/other"),
						Source:     "https://some.etc/common",
						ConfigFile: project.NewPath("/other/terragrunt.hcl"),
						DependsOn:  paths("/common.hcl"),
					},
				},
			},
		},
		{
			name: "configuration read that has an include with deep merge",
			layout: []string{
				`f:common.hcl:inputs = {
  region = "eu"
  tags = {
    a = "1"
  }
}
`,
				`f:other/config.hcl:include "common" {
  path           = find_in_parent_folders("common.hcl")
  merge_strategy = "deep"
}

inputs = {
  tags = {
    b = "2"
  }
}
`,
				`f:app/terragrunt.hcl:locals {
  other = read_terragrunt_config("../other/config.hcl")
}

terraform {
  source = "https://some.etc/${local.other.inputs.region}-${join("", keys(local.other.inputs.tags))}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/eu-ab",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/common.hcl", "/other/config.hcl"),
					},
				},
			},
		},
		{
			name: "source that depends on the outputs of a dependency of a configuration read",
			layout: []string{
				`f:other/config.hcl:dependency "vpc" {
  config_path = "../vpc"
}
`,
				`f:app/terragrunt.hcl:locals {
  other = read_terragrunt_config("../other/config.hcl")
}

terraform {
  source = "https://some.etc/${try(local.other.dependency.vpc.outputs.name, "default")}"
}
`,
			},
			// A source that cannot be determined is an error, as it was
			// for the embedded Terragrunt library.
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			// Terragrunt converts a string to a boolean as HCL does: "1"
			// and "0" are booleans too.
			name: "booleans of an include and of dependencies given as strings",
			layout: []string{
				`f:inc/root.hcl:inputs = { name = "ok" }`,
				`f:db/terragrunt.hcl:` + prjSource,
				`f:vpc/terragrunt.hcl:` + prjSource,
				`f:app/terragrunt.hcl:include "root" {
  path   = "../inc/root.hcl"
  expose = "1"
}

dependency "db" {
  config_path = "../db"
  enabled     = "0"
}

dependency "vpc" {
  config_path = "../vpc"
  enabled     = "1"
}

terraform {
  source = "https://some.etc/${include.root.inputs.name}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/ok",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl"),
						After:            paths("/vpc"),
						DependencyBlocks: paths("/vpc"),
						DependsOn:        paths("/inc/root.hcl", "/vpc"),
					},
					module("/db"),
					module("/vpc"),
				},
			},
		},
		{
			name: "dependency enabled given as a string HCL does not convert",
			layout: []string{
				`f:app/terragrunt.hcl:` + prjSource + `
dependency "db" {
  config_path = "../db"
  enabled     = "True"
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "include expose given as a string HCL does not convert",
			layout: []string{
				`f:inc/root.hcl:inputs = { name = "ok" }`,
				`f:app/terragrunt.hcl:` + prjSource + `
include "root" {
  path   = "../inc/root.hcl"
  expose = "t"
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "source and dependencies that use the path to and from the repository root",
			layout: []string{
				`f:shared/terragrunt.hcl:` + prjSource,
				`f:network/terragrunt.hcl:` + prjSource,
				`f:env/app/terragrunt.hcl:terraform {
  source = "https://some.etc/${get_path_from_repo_root()}/${get_path_to_repo_root()}"
}

dependencies {
  paths = [
    "${get_terragrunt_dir()}/${get_path_to_repo_root()}/network",
    "${get_repo_root()}/${get_path_from_repo_root()}/../../shared",
  ]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/env/app"),
						Source:     "https://some.etc/env/app/../..",
						ConfigFile: project.NewPath("/env/app/terragrunt.hcl"),
						After:      paths("/network", "/shared"),
					},
					module("/network"),
					module("/shared"),
				},
			},
		},
		{
			name: "try of an environment variable that is not set",
			layout: []string{
				`f:app/terragrunt.hcl:terraform {
  source = "https://some.etc/${try(get_env("` + unsetEnvVar + `"), "fallback")}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/fallback",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
					},
				},
			},
		},
		{
			// Without an include, the include is the unit itself.
			name: "path functions of the include without an include",
			layout: []string{
				`f:app/terragrunt.hcl:terraform {
  source = "https://some.etc/${path_relative_to_include()}/${path_relative_from_include()}/${basename(get_parent_terragrunt_dir())}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/././app",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
					},
				},
			},
		},
		{
			// Terragrunt fails on a configuration that reads itself
			// through another configuration.
			name: "source that depends on a configuration that reads itself through another",
			layout: []string{
				`f:cfg/other.hcl:locals {
  name  = "other"
  cycle = read_terragrunt_config("../cycle/terragrunt.hcl")
}
`,
				`f:cycle/terragrunt.hcl:locals {
  other = read_terragrunt_config("../cfg/other.hcl")
}

terraform {
  source = "https://some.etc/${local.other.locals.name}"
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			// try catches the configuration that reads itself, directly,
			// through another configuration, and when an included file
			// reads the unit.
			name: "try of a configuration that reads itself",
			layout: []string{
				`f:self/terragrunt.hcl:locals {
  self = try(read_terragrunt_config("terragrunt.hcl"), { locals = { name = "fallback" } })
}

terraform {
  source = "https://some.etc/${local.self.locals.name}"
}
`,
				`f:cfg/other.hcl:locals {
  name  = "other"
  cycle = read_terragrunt_config("../cycle/terragrunt.hcl")
}
`,
				`f:cycle/terragrunt.hcl:locals {
  other = try(read_terragrunt_config("../cfg/other.hcl"), { locals = { name = "fallback" } })
}

terraform {
  source = "https://some.etc/${local.other.locals.name}"
}
`,
				`f:inc/root.hcl:locals {
  unit = try(read_terragrunt_config("${get_original_terragrunt_dir()}/terragrunt.hcl").locals.name, "fallback")
}

terraform {
  source = "https://some.etc/${local.unit}"
}
`,
				`f:included/terragrunt.hcl:include "root" {
  path = "../inc/root.hcl"
}

locals {
  name = "unit"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/cycle"),
						Source:     "https://some.etc/fallback",
						ConfigFile: project.NewPath("/cycle/terragrunt.hcl"),
						DependsOn:  paths("/cfg/other.hcl"),
					},
					{
						Path:       project.NewPath("/included"),
						Source:     "https://some.etc/fallback",
						ConfigFile: project.NewPath("/included/terragrunt.hcl"),
						DependsOn:  paths("/inc/root.hcl"),
					},
					{
						Path:       project.NewPath("/self"),
						Source:     "https://some.etc/fallback",
						ConfigFile: project.NewPath("/self/terragrunt.hcl"),
					},
				},
			},
		},
		{
			// Terragrunt rejects a dependency that sets config_path to
			// null without disabling itself, also in a configuration read.
			name: "configuration read whose deep merge sets a dependency config_path to null",
			layout: []string{
				`f:root.hcl:dependency "db" {
  config_path = "../db"
}
`,
				`f:cfg/app.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

dependency "db" {
  config_path = null
}
`,
				`f:app/terragrunt.hcl:locals {
  app = read_terragrunt_config("../cfg/app.hcl")
}

terraform {
  source = "https://some.etc/${local.app.dependency.db.config_path}"
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "configuration read with a disabled dependency whose config_path is null",
			layout: []string{
				`f:cfg/app.hcl:dependency "db" {
  config_path = null
  enabled     = false
}
`,
				`f:app/terragrunt.hcl:locals {
  app = read_terragrunt_config("../cfg/app.hcl")
}

terraform {
  source = "https://some.etc/${local.app.dependency.db.enabled}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/false",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/cfg/app.hcl"),
					},
				},
			},
		},
		{
			// The block that sets config_path to null disables itself, so
			// the deep merge keeps the path of the include.
			name: "configuration read with a disabled dependency that sets config_path to null in a deep merge",
			layout: []string{
				`f:root.hcl:dependency "db" {
  config_path = "../db"
}
`,
				`f:cfg/app.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

dependency "db" {
  config_path = null
  enabled     = false
}
`,
				`f:reader/terragrunt.hcl:locals {
  app = read_terragrunt_config("../cfg/app.hcl")
}

terraform {
  source = "https://some.etc/${local.app.dependency.db.config_path}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/reader"),
						Source:     "https://some.etc/../db",
						ConfigFile: project.NewPath("/reader/terragrunt.hcl"),
						DependsOn:  paths("/cfg/app.hcl", "/root.hcl"),
					},
				},
			},
		},
		{
			// A null in the inputs replaces the input of the include. An
			// inputs attribute that is null is not set.
			name: "inputs that are null in a configuration read",
			layout: []string{
				`f:root.hcl:inputs = {
  a = "x"
  t = {
    a = "x"
    b = "y"
  }
}
`,
				`f:cfg/shallow.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

inputs = {
  a = null
}
`,
				`f:cfg/deep.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

inputs = {
  a = null
  t = {
    a = null
  }
}
`,
				`f:cfg/none.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

inputs = null
`,
				`f:app/terragrunt.hcl:locals {
  shallow = read_terragrunt_config("../cfg/shallow.hcl").inputs
  deep    = read_terragrunt_config("../cfg/deep.hcl").inputs
  none    = read_terragrunt_config("../cfg/none.hcl").inputs
}

terraform {
  source = "https://some.etc/${local.shallow.a == null ? "null" : local.shallow.a}-${local.deep.a == null ? "null" : local.deep.a}-${local.deep.t.a == null ? "null" : local.deep.t.a}-${local.deep.t.b}-${local.none.a}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/null-null-null-y-x",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/cfg/deep.hcl", "/cfg/none.hcl", "/cfg/shallow.hcl", "/root.hcl"),
					},
				},
			},
		},

		// For expressions that read files.
		{
			name: "for expression that reads files over a list that is not known",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = [for f in dependency.b.outputs.files : file(f)]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			name: "for expression that reads files with a condition that is not known",
			layout: []string{
				`f:a.txt:a`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = [for f in ["a.txt"] : file(f) if dependency.b.outputs.enabled]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			name: "for expression that reads the files that a decrypted file lists",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = { for name, path in yamldecode(sops_decrypt_file("secrets.enc.yaml")) : name => file(path) }
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/secrets.enc.yaml"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "Terramate does not decrypt files"},
						},
					},
				},
			},
		},
		{
			name: "nested for expression that reads files over a list that is not known",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = [for dir in ["a", "b"] : [for f in dependency.b.outputs.files[dir] : file("${dir}/${f}")]]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			name: "for expression that reads known files and uses values that are not known",
			layout: []string{
				`f:a.txt:a`,
				`f:b.txt:b`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = [for f in ["a.txt", "b.txt"] : "${file(f)}-${dependency.b.outputs.name}"]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/a.txt", "/b.txt"),
					},
				},
			},
		},

		// Templates that read files in a loop.
		{
			name: "template that reads files in a loop over a list that is not known",
			layout: []string{
				`f:docs.tftpl:%{ for f in files }${file(f)}%{ endfor }`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = templatefile("docs.tftpl", { files = dependency.b.outputs.files })
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/docs.tftpl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			name: "template that reads files in a for expression over a list that is not known",
			layout: []string{
				`f:docs.tftpl:${join(",", [for f in files : file(f)])}`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = templatefile("docs.tftpl", { files = dependency.b.outputs.files })
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/docs.tftpl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			name: "template that reads files in a loop with variables that are not known",
			layout: []string{
				`f:docs.tftpl:%{ for f in files }${file(f)}%{ endfor }`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = templatefile("docs.tftpl", dependency.b.outputs)
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/docs.tftpl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			name: "template that reads files in a nested loop over a list that is not known",
			layout: []string{
				`f:docs.tftpl:%{ for d in dirs }%{ for f in files[d] }${file("${d}/${f}")}%{ endfor }%{ endfor }`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = templatefile("docs.tftpl", { dirs = ["a"], files = dependency.b.outputs.files })
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/docs.tftpl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			// A template renders both branches of a conditional, so the
			// reads are recorded even if the condition is not known.
			name: "template that reads a file in a conditional that is not known",
			layout: []string{
				`f:a.txt:a`,
				`f:docs.tftpl:%{ if enabled }${file("a.txt")}%{ endif }`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = templatefile("docs.tftpl", { enabled = dependency.b.outputs.enabled })
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/a.txt", "/docs.tftpl"),
					},
				},
			},
		},
		{
			// HCL evaluates both branches of a conditional before its
			// condition, in a directive as in an expression.
			name: "template that reads files in both branches of a conditional that is not known",
			layout: []string{
				`f:a.txt:a`,
				`f:b.txt:b`,
				`f:c.txt:c`,
				`f:d.txt:d`,
				`f:docs.tftpl:${enabled ? file("a.txt") : file("b.txt")}%{ if enabled }${file("c.txt")}%{ else }${file("d.txt")}%{ endif }`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = templatefile("docs.tftpl", { enabled = dependency.b.outputs.enabled })
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/a.txt", "/b.txt", "/c.txt", "/d.txt", "/docs.tftpl"),
					},
				},
			},
		},
		{
			name: "template that reads files in a conditional that is not known in a loop",
			layout: []string{
				`f:a.txt:a`,
				`f:b.txt:b`,
				`f:docs.tftpl:%{ for f in ["a.txt", "b.txt"] }%{ if enabled }${file(f)}%{ endif }%{ endfor }`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = templatefile("docs.tftpl", { enabled = dependency.b.outputs.enabled })
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/a.txt", "/b.txt", "/docs.tftpl"),
					},
				},
			},
		},
		{
			name: "template that reads known files in a loop and uses values that are not known",
			layout: []string{
				`f:a.txt:a`,
				`f:b.txt:b`,
				`f:docs.tftpl:%{ for f in ["a.txt", "b.txt"] }${file(f)}%{ endfor }-${name}`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = templatefile("docs.tftpl", { name = dependency.b.outputs.name })
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/a.txt", "/b.txt", "/docs.tftpl"),
					},
				},
			},
		},
		{
			// The loops run over known collections with known conditions,
			// so they read every file, as in Terragrunt.
			name: "nested for expressions that read known files and use values that are not known",
			layout: []string{
				`f:a/x.txt:x`,
				`f:b/y.txt:y`,
				`f:terragrunt.hcl:` + prjSource + `
locals {
  account = get_aws_account_id()
  docs = [for dir in ["a", "b"] : {
    files   = [for f in fileset(dir, "*.txt") : file("${dir}/${f}") if f != ""]
    account = local.account
  }]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/a", "/a/x.txt", "/b", "/b/y.txt"),
					},
				},
			},
		},
		{
			name: "nested template loops that read known files and use values that are not known",
			layout: []string{
				`f:a/x.txt:x`,
				`f:terragrunt.hcl:` + prjSource + `
locals {
  docs = "%{ for dir in ["a"] }%{ for f in ["x.txt"] }${file("${dir}/${f}")}%{ endfor }${get_aws_account_id()}%{ endfor }"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/a/x.txt"),
					},
				},
			},
		},
		{
			name: "template that reads known files in nested loops and uses values that are not known",
			layout: []string{
				`f:a/x.txt:x`,
				`f:docs.tftpl:%{ for d in ["a"] }%{ for f in [for n in ["x.txt"] : n if n != ""] }${file("${d}/${f}")}%{ endfor }%{ endfor }-${name}`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = templatefile("docs.tftpl", { name = dependency.b.outputs.name })
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/a/x.txt", "/docs.tftpl"),
					},
				},
			},
		},
		{
			name: "nested for expression that reads files with a condition that is not known",
			layout: []string{
				`f:a/x.txt:x`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = [for dir in ["a"] : [for f in ["x.txt"] : file("${dir}/${f}") if dependency.b.outputs.enabled]]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			name: "for expression that reads files in the collection of a nested for expression with a collection that is not known",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = [for dir in ["a"] : [for content in [for name in dependency.db.outputs.names : file("${dir}/${name}")] : content]]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			name: "for expression that reads files in the collection of a for expression with a collection that is not known",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = [for content in [for name in dependency.db.outputs.names : file(name)] : content]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			name: "for expression that reads files in the condition of a nested for expression with a collection that is not known",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = [for dir in ["a"] : [for f in ["x"] : f if try([for name in dependency.db.outputs.names : file("${dir}/${name}")], true) != null]]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			name: "template that reads files in the collection of a nested loop with a collection that is not known",
			layout: []string{
				`f:docs.tftpl:%{ for d in ["a"] }%{ for c in [for n in names : file("${d}/${n}")] }${c}%{ endfor }%{ endfor }`,
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  docs = templatefile("docs.tftpl", { names = dependency.db.outputs.names })
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/docs.tftpl"),
						UndeterminedReads: []tg.UndeterminedRead{
							{Reason: "the outputs and inputs of a dependency are not known to Terramate"},
						},
					},
				},
			},
		},
		{
			name: "module reading a file whose path is an expanded list",
			layout: []string{
				`f:doc.txt:doc`,
				`f:terragrunt.hcl:` + prjSource + `
locals {
  args = ["doc.txt"]
}

inputs = {
  doc = file(local.args...)
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/terragrunt.hcl"),
						DependsOn:  paths("/doc.txt"),
					},
				},
			},
		},
		{
			name: "file that is not found in a parent folder is no trigger",
			layout: []string{
				`f:terragrunt.hcl:` + prjSource + `
inputs = {
  env      = try(find_in_parent_folders("env.hcl"), "none")
  fallback = find_in_parent_folders("env.hcl", "default.hcl")
}
`,
			},
			want: want{
				modules: tg.Modules{module("/")},
			},
		},
		{
			// Terragrunt reads no file if find_in_parent_folders fails, and
			// try catches the error.
			name: "configuration that is not found in a parent folder in try is no trigger",
			layout: []string{
				`f:abc/terragrunt.hcl:` + prjSource + `
locals {
  env      = try(read_terragrunt_config(find_in_parent_folders("env.hcl")), null)
  is_set   = can(read_terragrunt_config(find_in_parent_folders("env.hcl")))
  vars     = try(read_tfvars_file(find_in_parent_folders("env.tfvars")), "{}")
}
`,
			},
			want: want{
				modules: tg.Modules{module("/abc")},
			},
		},
		{
			// Terragrunt evaluates the arguments of try in order, and stops
			// at the first one that does not fail.
			name: "try does not read its fallback if the first argument succeeds",
			layout: []string{
				`f:application.hcl:locals {
  name = "parent"
}
`,
				`f:abc/application.hcl:locals {
  name = "app"
}
`,
				`f:abc/terragrunt.hcl:` + prjSource + `
locals {
  app = try(read_terragrunt_config("application.hcl"), read_terragrunt_config(find_in_parent_folders("application.hcl")))
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						DependsOn:  paths("/abc/application.hcl"),
					},
				},
			},
		},
		{
			name: "try reads its fallback if the first argument fails",
			layout: []string{
				`f:application.hcl:locals {
  name = "parent"
}
`,
				`f:abc/terragrunt.hcl:` + prjSource + `
locals {
  app = try(read_terragrunt_config("application.hcl"), read_terragrunt_config(find_in_parent_folders("application.hcl")))
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/abc"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/abc/terragrunt.hcl"),
						// The file that the first argument looks for is a
						// trigger too: once it exists, it is read instead.
						DependsOn: paths("/abc/application.hcl", "/application.hcl"),
					},
				},
			},
		},
		{
			// Terramate cannot tell if the first argument fails, so the
			// fallback may be read.
			name: "try reads its fallback if the first argument is not known",
			layout: []string{
				`f:common.hcl:locals {
  name = "common"
}
`,
				`f:abc/terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = "../b"
}

locals {
  name = try(dependency.b.outputs.name, read_terragrunt_config(find_in_parent_folders("common.hcl")).locals.name)
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/abc"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/abc/terragrunt.hcl"),
						After:            paths("/b"),
						DependencyBlocks: paths("/b"),
						DependsOn:        paths("/b", "/common.hcl"),
					},
				},
			},
		},

		// Values that are marked as sensitive.
		{
			name: "facts and var files that are sensitive",
			layout: []string{
				`f:a/terragrunt.hcl:terraform {
  source = sensitive("https://some.etc/prj")

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = sensitive(["${get_terragrunt_dir()}/secret.tfvars"])
    arguments          = ["-var-file=${sensitive("other.tfvars")}"]
  }
}

dependency "b" {
  config_path = sensitive("../b")
  enabled     = sensitive(true)
}

dependencies {
  paths = sensitive(["../c"])
}

inputs = {
  doc = file(sensitive("doc.txt"))
}
`,
				`f:b/terragrunt.hcl:` + prjSource,
				`f:c/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/a"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/a/terragrunt.hcl"),
						After:            paths("/b", "/c"),
						DependencyBlocks: paths("/b"),
						DependsOn:        paths("/a/doc.txt", "/a/other.tfvars", "/a/secret.tfvars", "/b"),
					},
					module("/b"),
					module("/c"),
				},
			},
		},

		// A module that fails is reported.
		{
			name: "module that fails and whose configuration another module reads",
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
locals {
  b = read_terragrunt_config("../b/terragrunt.hcl")
}
`,
				`f:b/terragrunt.hcl:` + prjSource + `
include "root" {
  path = "does-not-exist.hcl"
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},

		// More of the JSON syntax.
		{
			name: "module in JSON syntax that is an array, with a block that is null",
			layout: []string{
				`f:a/terragrunt.hcl.json:[
  {
    "terraform": {
      "source": "https://some.etc/prj"
    },
    "dependency": null
  },
  {
    "dependencies": {
      "paths": ["../b"]
    },
    "inputs": {
      "script": "echo ${"
    }
  }
]
`,
				`f:b/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/a"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/a/terragrunt.hcl.json"),
						After:      paths("/b"),
					},
					module("/b"),
				},
			},
		},
		{
			// Terragrunt fails when it evaluates a string that is not a
			// template. Terramate evaluates the source.
			name: "module in JSON syntax whose source is not a template",
			layout: []string{
				`f:terragrunt.hcl.json:{
  "terraform": {
    "source": "https://some.etc/${"
  }
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "module in JSON syntax whose source uses a local that is not a template",
			layout: []string{
				`f:terragrunt.hcl.json:{
  "locals": {
    "module": "prj-${"
  },
  "terraform": {
    "source": "https://some.etc/${local.module}"
  }
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			name: "module in JSON syntax that sets an attribute twice",
			layout: []string{
				`f:terragrunt.hcl.json:{
  "terraform": {
    "source": "https://some.etc/first",
    "source": "https://some.etc/second"
  }
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			// Since Terragrunt 1.1.0, the autoinclude file of the directory
			// of a unit is merged into the unit, and overrides it. Older
			// versions ignore it, so the dependency that it overrides is
			// a change trigger too.
			name: "autoinclude file of a unit",
			layout: []string{
				`f:app/terragrunt.hcl:` + prjSource + `
dependency "db" {
  config_path = "../db"
}

dependency "store" {
  config_path = "../cache"
}
`,
				`f:app/terragrunt.autoinclude.hcl:dependency "vpc" {
  config_path = "../vpc"
}

dependency "store" {
  config_path = "../vpc"
}

dependencies {
  paths = ["../cache"]
}

locals {
  cfg = file("cfg.txt")
}

inputs = {
  cfg = local.cfg
}
`,
				`f:app/cfg.txt:cfg`,
				`f:cache/terragrunt.hcl:` + prjSource,
				`f:db/terragrunt.hcl:` + prjSource,
				`f:vpc/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:                  project.NewPath("/app"),
						Source:                "https://some.etc/prj",
						ConfigFile:            project.NewPath("/app/terragrunt.hcl"),
						DependsOn:             paths("/app/cfg.txt", "/app/terragrunt.autoinclude.hcl", "/cache", "/db", "/vpc"),
						After:                 paths("/cache", "/db", "/vpc"),
						DependencyBlocks:      paths("/db", "/vpc"),
						OtherDependencyBlocks: paths("/cache"),
					},
					module("/cache"),
					module("/db"),
					module("/vpc"),
				},
			},
		},
		{
			// The module of each version is tracked: the local source of
			// the older versions is read as a whole.
			name: "autoinclude file that sets another local source",
			layout: []string{
				`f:modules/a/main.tf:# a`,
				`f:modules/b/main.tf:# b`,
				`f:app/terragrunt.hcl:terraform {
  source = "../modules//a"
}
`,
				`f:app/terragrunt.autoinclude.hcl:terraform {
  source = "../modules/b"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:              project.NewPath("/app"),
						Source:            "../modules/b",
						ConfigFile:        project.NewPath("/app/terragrunt.hcl"),
						DependsOn:         paths("/app/terragrunt.autoinclude.hcl", "/modules/a"),
						UndeterminedReads: []tg.UndeterminedRead{{Reason: reasonAutoincludeDisagree}},
					},
				},
			},
		},
		{
			// Older versions take the source of the unit, or no source, so
			// the source is not determined.
			name: "autoinclude file that sets the source of a unit",
			layout: []string{
				`f:app/terragrunt.hcl:locals {
  name = "app"
}
`,
				`f:app/terragrunt.autoinclude.hcl:terraform {
  source = "https://some.etc/auto"
}
`,
				`f:prj/terragrunt.hcl:` + prjSource,
				`f:prj/terragrunt.autoinclude.hcl:terraform {
  source = "https://some.etc/auto"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/auto",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/app/terragrunt.autoinclude.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{{
							Reason: reasonAutoincludeDisagree + "; for Terragrunt before 1.1.0, the configuration is no module",
						}},
					},
					{
						Path:              project.NewPath("/prj"),
						Source:            "https://some.etc/auto",
						ConfigFile:        project.NewPath("/prj/terragrunt.hcl"),
						DependsOn:         paths("/prj/terragrunt.autoinclude.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{{Reason: reasonAutoincludeDisagree}},
					},
				},
			},
		},
		{
			// The autoinclude file of the directory of an included file is
			// merged into the included file. It is evaluated with the
			// functions of the unit, and reads files relative to itself.
			name: "autoinclude file of an included file",
			layout: []string{
				`f:inc/root.hcl:` + prjSource,
				`f:inc/terragrunt.autoinclude.hcl:dependency "net" {
  config_path = "${get_terragrunt_dir()}/../net"
}

locals {
  data = file("data.txt")
}
`,
				`f:inc/data.txt:data`,
				`f:net/terragrunt.hcl:` + prjSource,
				`f:web/terragrunt.hcl:include "root" {
  path = "../inc/root.hcl"
}
`,
			},
			want: want{
				modules: tg.Modules{
					module("/net"),
					{
						Path:             project.NewPath("/web"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/web/terragrunt.hcl"),
						DependsOn:        paths("/inc/data.txt", "/inc/root.hcl", "/inc/terragrunt.autoinclude.hcl", "/net"),
						After:            paths("/net"),
						DependencyBlocks: paths("/net"),
					},
				},
			},
		},
		{
			// Versions before 1.1.0 take the local source and the
			// dependency that the autoinclude file overrides. The sources
			// differ, so the source is not determined, and the local
			// source and the dependency are change triggers.
			name: "autoinclude file that overrides a local source and a dependency",
			layout: []string{
				`f:modules/app/main.tf:# app`,
				`f:app/terragrunt.hcl:terraform {
  source = "../modules/app"
}

dependency "x" {
  config_path = "../a"
}
`,
				`f:app/terragrunt.autoinclude.hcl:terraform {
  source = "https://some.etc/remote"
}

dependency "x" {
  config_path = "../b"
}
`,
				`f:a/terragrunt.hcl:` + prjSource,
				`f:b/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{
					module("/a"),
					{
						Path:                  project.NewPath("/app"),
						Source:                "https://some.etc/remote",
						ConfigFile:            project.NewPath("/app/terragrunt.hcl"),
						DependsOn:             paths("/a", "/app/terragrunt.autoinclude.hcl", "/b", "/modules/app"),
						After:                 paths("/b"),
						DependencyBlocks:      paths("/b"),
						OtherDependencyBlocks: paths("/a"),
						UndeterminedReads:     []tg.UndeterminedRead{{Reason: reasonAutoincludeDisagree}},
					},
					module("/b"),
				},
			},
		},
		{
			// An exposed include has the values of its autoinclude file,
			// which override its own. Its locals are its own.
			name: "autoinclude file of an exposed include",
			layout: []string{
				`f:inc/root.hcl:locals {
  name = "root"
}

inputs = {
  region = "eu"
  keep   = "k"
}
`,
				`f:inc/terragrunt.autoinclude.hcl:locals {
  name = "auto"
}

inputs = {
  region = "auto"
}
`,
				`f:web/terragrunt.hcl:include "root" {
  path   = "../inc/root.hcl"
  expose = true
}

terraform {
  source = "https://some.etc/${include.root.inputs.region}/${include.root.inputs.keep}/${include.root.locals.name}"
}
`,
				`f:whole/terragrunt.hcl:include {
  path   = "../inc/root.hcl"
  expose = true
}

locals {
  all = include
}

terraform {
  source = "https://some.etc/${local.all.inputs.region}/${local.all.locals.name}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:              project.NewPath("/web"),
						Source:            "https://some.etc/auto/k/root",
						ConfigFile:        project.NewPath("/web/terragrunt.hcl"),
						DependsOn:         paths("/inc/root.hcl", "/inc/terragrunt.autoinclude.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{{Reason: reasonAutoincludeDisagree}},
					},
					{
						Path:              project.NewPath("/whole"),
						Source:            "https://some.etc/auto/root",
						ConfigFile:        project.NewPath("/whole/terragrunt.hcl"),
						DependsOn:         paths("/inc/root.hcl", "/inc/terragrunt.autoinclude.hcl"),
						UndeterminedReads: []tg.UndeterminedRead{{Reason: reasonAutoincludeDisagree}},
					},
				},
			},
		},
		{
			name: "autoinclude file of a configuration that is read",
			layout: []string{
				`f:shared/common.hcl:inputs = {
  region = "eu"
}
`,
				`f:shared/terragrunt.autoinclude.hcl:locals {
  x = file("x.txt")
}

inputs = {
  region = "auto"
}
`,
				`f:shared/x.txt:x`,
				`f:api/terragrunt.hcl:locals {
  common = read_terragrunt_config("../shared/common.hcl")
}

terraform {
  source = "https://some.etc/${local.common.inputs.region}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:              project.NewPath("/api"),
						Source:            "https://some.etc/auto",
						ConfigFile:        project.NewPath("/api/terragrunt.hcl"),
						DependsOn:         paths("/shared/common.hcl", "/shared/terragrunt.autoinclude.hcl", "/shared/x.txt"),
						UndeterminedReads: []tg.UndeterminedRead{{Reason: reasonAutoincludeDisagree}},
					},
				},
			},
		},
		{
			// The files that an autoinclude file includes get no
			// autoinclude file of their own.
			name: "autoinclude file that includes a file",
			layout: []string{
				`f:app/terragrunt.hcl:` + prjSource,
				`f:app/terragrunt.autoinclude.hcl:include "common" {
  path = "../common/common.hcl"
}
`,
				`f:common/common.hcl:dependency "db" {
  config_path = "../db"
}
`,
				`f:common/terragrunt.autoinclude.hcl:dependency "vpc" {
  config_path = "../vpc"
}
`,
				`f:db/terragrunt.hcl:` + prjSource,
				`f:vpc/terragrunt.hcl:` + prjSource,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl"),
						DependsOn:        paths("/app/terragrunt.autoinclude.hcl", "/common/common.hcl", "/db"),
						After:            paths("/db"),
						DependencyBlocks: paths("/db"),
					},
					module("/db"),
					module("/vpc"),
				},
			},
		},
		{
			// Terragrunt 1.2.4 fails on a dependency block whose
			// config_path is null, in an autoinclude file too. Versions
			// before 1.1.0 ignore the file, so the block is taken as a
			// dependency that is not enabled, as in a unit that no deep
			// merge merges it into.
			name: "autoinclude file with a dependency whose config_path is null",
			layout: []string{
				`f:app/terragrunt.hcl:` + prjSource,
				`f:app/terragrunt.autoinclude.hcl:dependency "none" {
  config_path = null
}

dependency "db" {
  config_path = "../db"
}
`,
				`f:db/terragrunt.hcl:` + prjSource,
				`f:db/terragrunt.autoinclude.hcl:locals {
  common = read_terragrunt_config("../shared/common.hcl")
}
`,
				`f:shared/common.hcl:locals {}`,
				`f:shared/terragrunt.autoinclude.hcl:dependency "none" {
  config_path = null
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl"),
						DependsOn:        paths("/app/terragrunt.autoinclude.hcl", "/db"),
						After:            paths("/db"),
						DependencyBlocks: paths("/db"),
					},
					{
						Path:       project.NewPath("/db"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/db/terragrunt.hcl"),
						DependsOn:  paths("/db/terragrunt.autoinclude.hcl", "/shared/common.hcl", "/shared/terragrunt.autoinclude.hcl"),
					},
				},
			},
		},
		{
			// Terragrunt 1.1.0 and later fail on the cycle too. Older
			// versions ignore the autoinclude file.
			name: "modules with a dependency cycle through an autoinclude file",
			layout: []string{
				`f:a/terragrunt.hcl:` + prjSource + `
dependency "b" {
  config_path = "../b"
}
`,
				`f:b/terragrunt.hcl:` + prjSource,
				`f:b/terragrunt.autoinclude.hcl:dependency "a" {
  config_path = "../a"
}
`,
			},
			want: want{err: errors.E(tg.ErrDependencyCycle)},
		},
	}
}

func TestExtractorReportsWhyAFactIsNotKnown(t *testing.T) {
	t.Parallel()

	type testcase struct {
		name   string
		config string
		// wantPos is the position of the expression in the configuration.
		wantPos    string
		wantReason string
	}

	for _, tc := range []testcase{
		{
			name: "source that depends on a dependency",
			config: `terraform {
  source = "https://some.etc/${dependency.b.outputs.name}"
}
`,
			wantPos:    ":2,12",
			wantReason: "cannot determine terraform.source: the outputs and inputs of a dependency are not known to Terramate",
		},
		{
			// Terragrunt evaluates the include blocks before the feature
			// flags.
			name: "include path that depends on a feature flag",
			config: `feature "root" {
  default = "root.hcl"
}

include "root" {
  path = find_in_parent_folders(feature.root.value)
}
` + prjSource,
			wantReason: "an include block cannot refer to the variable feature",
		},
		{
			name: "source that depends on a feature flag whose default refers to a feature flag",
			config: `feature "region" {
  default = "eu"
}

feature "module" {
  default = "prj-${feature.region.value}"
}

terraform {
  source = "https://some.etc/${feature.module.value}"
}
`,
			// Terragrunt fails on such a default.
			wantPos:    ":10,12",
			wantReason: "cannot determine terraform.source: the default of a feature flag refers to the variable feature",
		},
		{
			name: "dependency whose path depends on a configuration that reads itself",
			config: prjSource + `
locals {
  self = read_terragrunt_config("terragrunt.hcl")
}

dependency "b" {
  config_path = local.self.locals.self.inputs.path
}
`,
			wantPos:    ":10,17",
			wantReason: "terragrunt.hcl reads itself",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.New(t)
			s.BuildTree([]string{`f:mod/terragrunt.hcl:` + tc.config})

			_, err := tg.ScanModules(s.RootDir(), project.NewPath("/"), true)
			assert.Error(t, err)
			for _, want := range []string{
				filepath.Join(s.RootDir(), "mod", "terragrunt.hcl") + tc.wantPos,
				tc.wantReason,
			} {
				assert.IsTrue(t, strings.Contains(err.Error(), want), "want %q in the error: %v", want, err)
			}
			assert.IsTrue(t, !strings.HasSuffix(strings.TrimSpace(err.Error()), ":"),
				"the error has no reason: %v", err)
		})
	}
}

// Terramate runs Terragrunt with its own environment, so a feature flag that
// the environment sets has its value in Terragrunt too. The test changes the
// environment, so it does not run in parallel.
func TestExtractorTakesFeatureFlagsFromTheEnvironment(t *testing.T) {
	const readsEnv = `feature "env" {
  default = "dev"
}

locals {
  env = read_terragrunt_config("${get_repo_root()}/${feature.env.value}.hcl")
}

terraform {
  source = "https://some.etc/${local.env.locals.name}"
}
`
	type testcase struct {
		name   string
		env    map[string]string
		config string

		wantSource    string
		wantDependsOn project.Paths
		wantReason    string
	}

	for _, tc := range []testcase{
		{
			name:          "default",
			config:        readsEnv,
			wantSource:    "https://some.etc/dev",
			wantDependsOn: paths("/dev.hcl"),
		},
		{
			name:          "value set by TG_FEATURE",
			env:           map[string]string{"TG_FEATURE": "other=x, env = prod "},
			config:        readsEnv,
			wantSource:    "https://some.etc/prod",
			wantDependsOn: paths("/prod.hcl"),
		},
		{
			name:          "value set by the deprecated TERRAGRUNT_FEATURE",
			env:           map[string]string{"TG_FEATURE": "env=dev", "TERRAGRUNT_FEATURE": "env=prod"},
			config:        readsEnv,
			wantSource:    "https://some.etc/prod",
			wantDependsOn: paths("/prod.hcl"),
		},
		{
			name: "bool flag",
			env:  map[string]string{"TG_FEATURE": "prod=true"},
			config: `feature "prod" {
  default = false
}

terraform {
  source = "https://some.etc/${feature.prod.value ? "prod" : "dev"}"
}
`,
			wantSource: "https://some.etc/prod",
		},
		{
			name: "flag that is not declared",
			env:  map[string]string{"TG_FEATURE": "extra=prod"},
			config: `terraform {
  source = "https://some.etc/${try(feature.extra.value, "dev")}"
}
`,
			wantSource: "https://some.etc/prod",
		},
		{
			name: "bool flag set to something else",
			env:  map[string]string{"TG_FEATURE": "prod=maybe"},
			config: `feature "prod" {
  default = false
}

terraform {
  source = "https://some.etc/${feature.prod.value ? "prod" : "dev"}"
}
`,
			wantReason: `TG_FEATURE sets the feature flag prod, whose default is a bool, to "maybe"`,
		},
		{
			name:       "value that is not a list of KEY=VALUE pairs",
			env:        map[string]string{"TG_FEATURE": "env"},
			config:     readsEnv,
			wantReason: "TG_FEATURE is not a list of KEY=VALUE pairs, so Terragrunt does not run",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for env, val := range tc.env {
				t.Setenv(env, val)
			}
			s := sandbox.New(t)
			s.BuildTree([]string{
				`f:dev.hcl:locals { name = "dev" }`,
				`f:prod.hcl:locals { name = "prod" }`,
				`f:app/terragrunt.hcl:` + tc.config,
			})

			modules, err := tg.ScanModules(s.RootDir(), project.NewPath("/"), true)
			if tc.wantReason != "" {
				// Terragrunt fails on such feature flags.
				assert.Error(t, err)
				assert.IsTrue(t, strings.Contains(err.Error(), tc.wantReason),
					"error %q does not tell %q", err, tc.wantReason)
				return
			}
			assert.NoError(t, err)
			assert.EqualInts(t, 1, len(modules))
			assert.EqualStrings(t, tc.wantSource, modules[0].Source)
			assert.EqualStrings(t,
				strings.Join(tc.wantDependsOn.Strings(), "\n"),
				strings.Join(modules[0].DependsOn.Strings(), "\n"))
		})
	}
}

// Terramate loads a module with an empty command line of Terragrunt, as the
// embedded Terragrunt library did: a source built from it is known. A source
// that cannot be determined is an error, as it was for the library.
func TestExtractorLoadsAModuleWhoseSourceUsesTheCommandLine(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		`f:root.hcl:locals { region = "eu" }`,
		`f:a/doc.txt:doc`,
		`f:a/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "../modules//${get_terraform_command()}"
}

dependency "b" {
  config_path = "../b"
}

inputs = {
  doc = file("doc.txt")
}
`,
		`f:b/terragrunt.hcl:` + prjSource,
		`f:modules/plan/main.tf:# plan`,
	})

	modules, err := tg.ScanModules(s.RootDir(), project.NewPath("/"), true)
	assert.NoError(t, err)
	assert.EqualInts(t, 2, len(modules))
	a, b := modules[0], modules[1]
	assert.EqualStrings(t, "/a", a.Path.String())
	assert.EqualStrings(t, "../modules//", a.Source)
	assert.EqualStrings(t, "/a/doc.txt,/b,/root.hcl", strings.Join(a.DependsOn.Strings(), ","))
	assert.EqualStrings(t, "/b", strings.Join(a.DependencyBlocks.Strings(), ","))
	assert.EqualStrings(t, "/b", b.Path.String())
	assert.EqualStrings(t, "https://some.etc/prj", b.Source)

	// Terragrunt 0.82.0 merges the feature flags of the environment and of
	// the command line, later versions take only the ones of the command
	// line. If the later versions do not know the source, the load fails.
	// If only Terragrunt 0.82.0 does not know it, it is a read that cannot
	// be determined.
	s.BuildTree([]string{`f:c/terragrunt.hcl:feature "aws" {
  default = false
}

terraform {
  source = feature.aws.value ? "../modules//${get_working_dir()}" : "https://some.etc/prj"
}
`})
	load := func(env tg.Env) (*tg.Module, error) {
		t.Helper()
		mod, _, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/c"), "terragrunt.hcl", true, env)
		return mod, err
	}
	_, err = load(tg.Env{Vars: map[string]string{"TG_FEATURE": "aws=false"}, Features: []string{"aws=true"}})
	assert.IsError(t, err, errors.E(tg.ErrParsing))
	assert.IsTrue(t, strings.Contains(err.Error(), "cannot determine terraform.source: the working directory of Terragrunt is only known when Terragrunt runs"),
		"unexpected error: %v", err)

	mod, err := load(tg.Env{Vars: map[string]string{"TG_FEATURE": "aws=true"}, Features: []string{"other=1"}})
	assert.NoError(t, err)
	assert.EqualStrings(t, "https://some.etc/prj", mod.Source)
	assert.EqualInts(t, 1, len(mod.UndeterminedReads), "undetermined reads: %+v", mod.UndeterminedReads)
}

// A source on which Terragrunt fails stays an error, wherever the value that
// fails comes from: an exposed include, a configuration that
// read_terragrunt_config reads, or the default of a feature flag. try
// catches a configuration that read_terragrunt_config fails to read, as in
// Terragrunt. Terragrunt fails to parse an include whose local fails, so try
// does not catch it.
func TestExtractorFailsOnASourceThatFailsInAnotherFile(t *testing.T) {
	t.Parallel()

	const exposeRoot = `include "root" {
  path   = find_in_parent_folders("root.hcl")
  expose = true
}
`
	const missing = `no file exists at "missing.txt"`

	type testcase struct {
		name   string
		layout []string
		// wantSource is the source of /app, if it loads.
		wantSource string
		// wantErr is part of the error, if /app fails to load.
		wantErr string
		// wantUndetermined is part of the reason of a read that cannot be
		// determined.
		wantUndetermined string
	}

	for _, tc := range []testcase{
		{
			name: "local of an exposed include",
			layout: []string{
				`f:root.hcl:locals { name = file("missing.txt") }`,
				`f:app/terragrunt.hcl:` + exposeRoot + `
terraform {
  source = "https://some.etc/${include.root.locals.name}"
}
`,
			},
			wantErr: missing,
		},
		{
			name: "exposed include as a whole",
			layout: []string{
				`f:root.hcl:locals { name = file("missing.txt") }`,
				`f:app/terragrunt.hcl:` + exposeRoot + `
terraform {
  source = "https://some.etc/${jsonencode(include.root)}"
}
`,
			},
			wantErr: missing,
		},
		{
			name: "inputs of an exposed include",
			layout: []string{
				`f:root.hcl:inputs = { name = file("missing.txt") }`,
				`f:app/terragrunt.hcl:` + exposeRoot + `
terraform {
  source = "https://some.etc/${include.root.inputs.name}"
}
`,
			},
			wantErr: missing,
		},
		{
			name: "local of an exposed include that refers to a local that fails",
			layout: []string{
				`f:root.hcl:locals {
  a = file("missing.txt")
  b = "x-${local.a}"
}
`,
				`f:app/terragrunt.hcl:` + exposeRoot + `
terraform {
  source = "https://some.etc/${include.root.locals.b}"
}
`,
			},
			wantErr: missing,
		},
		{
			name: "local that refers to a local of an exposed include that fails",
			layout: []string{
				`f:root.hcl:locals { name = file("missing.txt") }`,
				`f:app/terragrunt.hcl:` + exposeRoot + `
locals {
  name = include.root.locals.name
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
			},
			wantErr: missing,
		},
		{
			name: "try of a local of an exposed include that fails",
			layout: []string{
				`f:root.hcl:locals { name = file("missing.txt") }`,
				`f:app/terragrunt.hcl:` + exposeRoot + `
terraform {
  source = "https://some.etc/${try(include.root.locals.name, "fallback")}"
}
`,
			},
			wantErr: missing,
		},
		{
			name: "part of a configuration read that fails",
			layout: []string{
				`f:cfg/cfg.hcl:locals { name = file("missing.txt") }`,
				`f:app/terragrunt.hcl:locals {
  cfg = read_terragrunt_config("../cfg/cfg.hcl")
}

terraform {
  source = "https://some.etc/${local.cfg.locals.name}"
}
`,
			},
			wantErr: missing,
		},
		{
			name: "configuration read with another part that fails",
			layout: []string{
				`f:cfg/cfg.hcl:locals {
  name = "ok"
  bad  = file("missing.txt")
}
`,
				`f:app/terragrunt.hcl:locals {
  cfg = read_terragrunt_config("../cfg/cfg.hcl")
}

terraform {
  source = "https://some.etc/${local.cfg.locals.name}"
}
`,
			},
			wantErr: missing,
		},
		{
			name: "try of a configuration read that fails",
			layout: []string{
				`f:cfg/cfg.hcl:locals { name = file("missing.txt") }`,
				`f:app/terragrunt.hcl:locals {
  cfg = try(read_terragrunt_config("../cfg/cfg.hcl"), { locals = { name = "fallback" } })
}

terraform {
  source = "https://some.etc/${local.cfg.locals.name}"
}
`,
			},
			wantSource: "https://some.etc/fallback",
		},
		{
			name: "try of a known part of a configuration read with another part that fails",
			layout: []string{
				`f:cfg/cfg.hcl:locals {
  name = "ok"
  bad  = file("missing.txt")
}
`,
				`f:app/terragrunt.hcl:locals {
  name = try(read_terragrunt_config("../cfg/cfg.hcl").locals.name, "fallback")
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
			},
			wantSource: "https://some.etc/fallback",
		},
		{
			name: "default of a feature flag of an include that fails",
			layout: []string{
				`f:root.hcl:feature "name" {
  default = file("missing.txt")
}
`,
				`f:app/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "https://some.etc/${feature.name.value}"
}
`,
			},
			wantErr: missing,
		},
		{
			name: "default of a feature flag that fails",
			layout: []string{
				`f:app/terragrunt.hcl:feature "name" {
  default = file("missing.txt")
}

terraform {
  source = "https://some.etc/${feature.name.value}"
}
`,
			},
			wantErr: missing,
		},
		{
			// Terragrunt before 1.1.0 ignores the autoinclude file, so
			// the source is the one of the older versions.
			name: "autoinclude file of an exposed include that fails",
			layout: []string{
				`f:common/root.hcl:inputs = { name = "ok" }`,
				`f:common/terragrunt.autoinclude.hcl:inputs = { name = file("missing.txt") }`,
				`f:app/terragrunt.hcl:include "root" {
  path   = "../common/root.hcl"
  expose = true
}

terraform {
  source = "https://some.etc/${include.root.inputs.name}"
}
`,
			},
			wantSource:       "https://some.etc/ok",
			wantUndetermined: "Terragrunt 1.1.0 and later fail",
		},
		{
			name: "autoinclude file of a configuration read that fails",
			layout: []string{
				`f:cfg/cfg.hcl:inputs = { name = "ok" }`,
				`f:cfg/terragrunt.autoinclude.hcl:inputs = { name = file("missing.txt") }`,
				`f:app/terragrunt.hcl:locals {
  cfg = read_terragrunt_config("../cfg/cfg.hcl")
}

terraform {
  source = "https://some.etc/${local.cfg.inputs.name}"
}
`,
			},
			wantSource:       "https://some.etc/ok",
			wantUndetermined: "Terragrunt 1.1.0 and later fail",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.New(t)
			s.BuildTree(tc.layout)

			mod, _, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", false, tg.Env{})
			if tc.wantErr != "" {
				assert.Error(t, err, "loaded a module with the source %q", moduleSource(mod))
				assert.IsTrue(t, strings.Contains(err.Error(), tc.wantErr), "want %q in the error: %v", tc.wantErr, err)
				return
			}
			assert.NoError(t, err)
			assert.EqualStrings(t, tc.wantSource, mod.Source)
			if tc.wantUndetermined == "" {
				return
			}
			var reasons []string
			for _, u := range mod.UndeterminedReads {
				reasons = append(reasons, u.Reason)
			}
			joined := strings.Join(reasons, "\n")
			for _, want := range []string{tc.wantUndetermined, missing} {
				assert.IsTrue(t, strings.Contains(joined, want), "want %q in the undetermined reads: %s", want, joined)
			}
		})
	}
}

// Terragrunt fails on a feature flag without a default of a configuration or
// of a file that it includes and merges, whether or not a value refers to
// it, also in try, and also if the environment sets the flag.
func TestExtractorFailsOnAFeatureFlagWithoutDefault(t *testing.T) {
	t.Parallel()

	const noDefault = "the feature flag x has no default"

	type testcase struct {
		name   string
		layout []string
		env    tg.Env
		// wantSource is the source of /app, if it loads.
		wantSource string
		// wantErr is part of the error, if /app fails to load.
		wantErr string
	}

	for _, tc := range []testcase{
		{
			name: "source that refers to the flag",
			layout: []string{
				`f:app/terragrunt.hcl:feature "x" {}

terraform {
  source = "https://some.etc/${feature.x.value}"
}
`,
			},
			wantErr: noDefault,
		},
		{
			name: "source that refers to the flag in try",
			layout: []string{
				`f:app/terragrunt.hcl:feature "x" {}

terraform {
  source = "https://some.etc/${try(feature.x.value, "prj")}"
}
`,
			},
			wantErr: noDefault,
		},
		{
			name: "flag that the environment sets",
			env:  tg.Env{Vars: map[string]string{"TG_FEATURE": "x=prj"}},
			layout: []string{
				`f:app/terragrunt.hcl:feature "x" {}

terraform {
  source = "https://some.etc/${feature.x.value}"
}
`,
			},
			wantErr: noDefault,
		},
		{
			name: "flag that no value refers to",
			layout: []string{
				`f:app/terragrunt.hcl:feature "x" {}
` + prjSource,
			},
			wantErr: noDefault,
		},
		{
			name: "flag of an included file",
			layout: []string{
				`f:root.hcl:feature "x" {}`,
				`f:app/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}
` + prjSource,
			},
			wantErr: noDefault,
		},
		{
			name: "flag of a configuration read",
			layout: []string{
				`f:cfg.hcl:feature "x" {}

locals {
  name = "prj"
}
`,
				`f:app/terragrunt.hcl:locals {
  cfg = read_terragrunt_config("../cfg.hcl")
}

terraform {
  source = "https://some.etc/${local.cfg.locals.name}"
}
`,
			},
			wantErr: noDefault,
		},
		{
			// try catches the failure of read_terragrunt_config.
			name: "flag of a configuration read in try",
			layout: []string{
				`f:cfg.hcl:feature "x" {}

locals {
  name = "cfg"
}
`,
				`f:app/terragrunt.hcl:locals {
  cfg = try(read_terragrunt_config("../cfg.hcl"), { locals = { name = "prj" } })
}

terraform {
  source = "https://some.etc/${local.cfg.locals.name}"
}
`,
			},
			wantSource: "https://some.etc/prj",
		},
		{
			// Terragrunt 1.2.4 loads it.
			name: "flag of an included file that is not merged",
			layout: []string{
				`f:root.hcl:feature "x" {}`,
				`f:app/terragrunt.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "no_merge"
}
` + prjSource,
			},
			wantSource: "https://some.etc/prj",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.New(t)
			s.BuildTree(tc.layout)

			mod, _, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", false, tc.env)
			if tc.wantErr != "" {
				assert.Error(t, err, "loaded a module with the source %q", moduleSource(mod))
				assert.IsTrue(t, strings.Contains(err.Error(), tc.wantErr), "want %q in the error: %v", tc.wantErr, err)
				return
			}
			assert.NoError(t, err)
			assert.EqualStrings(t, tc.wantSource, mod.Source)
		})
	}
}

func moduleSource(mod *tg.Module) string {
	if mod == nil {
		return ""
	}
	return mod.Source
}

// A dependency that cannot be determined only matters where the dependencies
// are needed. Where they are not triggers of the module, the module is
// loaded with the rest of its facts. A dependency block is told apart from a
// path of dependencies.paths, which only orders the module.
func TestExtractorLoadsAModuleWhoseDependenciesAreNotKnown(t *testing.T) {
	t.Parallel()

	type testcase struct {
		name       string
		config     string
		wantReason string
		wantAfter  project.Paths
		wantBlock  bool
	}

	for _, tc := range []testcase{
		{
			name: "config_path",
			config: `dependency "vpc" {
  config_path = "../vpc-${get_working_dir()}"
}

dependency "db" {
  config_path = "../db"
}
`,
			wantReason: "cannot determine dependency.vpc.config_path: the working directory of Terragrunt is only known when Terragrunt runs",
			wantAfter:  paths("/db"),
			wantBlock:  true,
		},
		{
			name: "enabled",
			config: `dependency "vpc" {
  config_path = "../vpc"
  enabled     = get_working_dir() == "123"
}
`,
			wantReason: "cannot determine dependency.vpc.enabled: the working directory of Terragrunt is only known when Terragrunt runs",
			wantBlock:  true,
		},
		{
			name: "dependencies.paths",
			config: `dependencies {
  paths = ["../vpc-${get_working_dir()}"]
}
`,
			wantReason: "cannot determine dependencies.paths: the working directory of Terragrunt is only known when Terragrunt runs",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				`f:data.txt:data`,
				`f:app/terragrunt.hcl:` + prjSource + `
locals {
  data = file("../data.txt")
}
` + tc.config,
			})
			dir := project.NewPath("/app")

			// The dependencies are not triggers of the module.
			mod, isModule, err := tg.LoadModule(s.RootDir(), dir, "terragrunt.hcl", false)
			assert.NoError(t, err)
			assert.IsTrue(t, isModule)
			assert.EqualStrings(t, "https://some.etc/prj", mod.Source)
			assert.EqualStrings(t, "/data.txt", strings.Join(mod.DependsOn.Strings(), ","))
			assert.EqualStrings(t, strings.Join(tc.wantAfter.Strings(), ","), strings.Join(mod.After.Strings(), ","))
			assert.EqualInts(t, 1, len(mod.UnresolvedDependencies))
			assert.EqualStrings(t, tc.wantReason, mod.UnresolvedDependencies[0].Reason)
			assert.EqualStrings(t, "terragrunt.hcl", filepath.Base(mod.UnresolvedDependencies[0].Range.Filename))
			assert.IsTrue(t, mod.UnresolvedDependencies[0].DependencyBlock == tc.wantBlock,
				"want a dependency block: %t", tc.wantBlock)

			// The dependencies are triggers of the module.
			_, _, err = tg.LoadModule(s.RootDir(), dir, "terragrunt.hcl", true)
			assert.IsTrue(t, err != nil && strings.Contains(err.Error(), tc.wantReason),
				"want an error that tells %q, got %v", tc.wantReason, err)
		})
	}
}

// A dependency on which Terragrunt fails is an error, also where the
// dependencies are not needed. All verified versions fail on such a
// config_path, also in a disabled block, on such an enabled, and on such a
// path of dependencies.paths.
func TestExtractorFailsOnADependencyThatFails(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		config string
	}{
		{
			name: "config_path",
			config: `dependency "vpc" {
  config_path = file("missing.txt")
}
`,
		},
		{
			name: "config_path of a local that fails",
			config: `locals {
  vpc = file("missing.txt")
}

dependency "vpc" {
  config_path = local.vpc
}
`,
		},
		{
			name: "config_path of a disabled block",
			config: `dependency "vpc" {
  config_path = file("missing.txt")
  enabled     = false
}
`,
		},
		{
			name: "config_path of a block that is not known to be enabled",
			config: `dependency "vpc" {
  config_path = file("missing.txt")
  enabled     = get_working_dir() == "123"
}
`,
		},
		{
			name: "enabled",
			config: `dependency "vpc" {
  config_path = "../vpc"
  enabled     = file("missing.txt") == "true"
}
`,
		},
		{
			name: "dependencies.paths",
			config: `dependencies {
  paths = ["../vpc", file("missing.txt")]
}
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				`f:vpc/terragrunt.hcl:` + prjSource,
				`f:app/terragrunt.hcl:` + prjSource + tc.config,
			})
			for _, trackDependencies := range []bool{false, true} {
				_, _, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"),
					"terragrunt.hcl", trackDependencies)
				assert.IsTrue(t, err != nil && strings.Contains(err.Error(), "missing.txt"),
					"trackDependencies %t: want an error that names missing.txt, got %v", trackDependencies, err)
			}
		})
	}
}

// All verified Terragrunt versions evaluate the locals, the defaults of the
// feature flags, and the terraform, dependency, exclude and errors blocks of
// a unit and of the files that it merges, whatever uses them, and fail on a
// value that fails.
func TestExtractorFailsOnAValueThatNoFactNeeds(t *testing.T) {
	t.Parallel()

	const includeRoot = `include "root" {
  path = find_in_parent_folders("root.hcl")
}
`
	for _, tc := range []struct {
		name   string
		config string
		root   string
		// wantErr is a part of the error. If it is empty, the
		// configuration is a module.
		wantErr string
	}{
		{
			name:    "local that reads a missing configuration",
			config:  prjSource + `locals { a = read_terragrunt_config("missing.hcl") }`,
			wantErr: "missing.hcl",
		},
		{
			name:    "local that finds no file",
			config:  prjSource + `locals { a = find_in_parent_folders("missing.hcl") }`,
			wantErr: "missing.hcl",
		},
		{
			name:    "local that takes a variable that is not set",
			config:  prjSource + `locals { a = get_env("TM_TEST_NOT_SET") }`,
			wantErr: "TM_TEST_NOT_SET",
		},
		{
			name:    "local that refers to a local that does not exist",
			config:  prjSource + `locals { a = local.missing }`,
			wantErr: "missing",
		},
		{
			name:    "local that refers to itself",
			config:  prjSource + `locals { a = local.a }`,
			wantErr: "refers to itself",
		},
		{
			name:    "local of a configuration without source",
			config:  `locals { a = file("missing.txt") }`,
			wantErr: "missing.txt",
		},
		{
			name:    "local of an included file",
			config:  prjSource + includeRoot,
			root:    `locals { a = file("missing.txt") }`,
			wantErr: "missing.txt",
		},
		{
			name:    "source of an included file that the unit overrides",
			config:  prjSource + includeRoot,
			root:    `terraform { source = file("missing.txt") }`,
			wantErr: "missing.txt",
		},
		{
			name:    "default of a feature flag",
			config:  prjSource + "feature \"a\" {\n  default = file(\"missing.txt\")\n}\n",
			wantErr: "missing.txt",
		},
		{
			// Terragrunt evaluates the defaults without the variable.
			name: "default of a feature flag that refers to another feature flag",
			config: prjSource + `feature "a" {
  default = "a"
}
feature "b" {
  default = feature.a.value
}
`,
			wantErr: "variable feature",
		},
		{
			name: "arguments of a terraform block",
			config: `terraform {
  source = "https://some.etc/prj"
  extra_arguments "a" {
    commands  = ["plan"]
    arguments = [file("missing.txt")]
  }
}
`,
			wantErr: "missing.txt",
		},
		{
			name: "mock outputs of a dependency that is disabled",
			config: prjSource + `dependency "a" {
  config_path  = "../a"
  enabled      = false
  mock_outputs = { b = file("missing.txt") }
}
`,
			wantErr: "missing.txt",
		},
		{
			name: "exclude block",
			config: prjSource + `exclude {
  if      = file("missing.txt")
  actions = ["all"]
}
`,
			wantErr: "missing.txt",
		},
		{
			name: "errors block",
			config: prjSource + `errors {
  retry "a" {
    retryable_errors   = [file("missing.txt")]
    max_attempts       = 1
    sleep_interval_sec = 1
  }
}
`,
			wantErr: "missing.txt",
		},
		{
			name:    "local of a file that a configuration read includes",
			config:  prjSource + `locals { a = read_terragrunt_config("../cfg/cfg.hcl") }`,
			root:    `locals { a = file("missing.txt") }`,
			wantErr: "missing.txt",
		},
		{
			name:   "local whose failure try catches",
			config: prjSource + `locals { a = try(file("missing.txt"), "") }`,
		},
		{
			name:   "local whose failure is in a branch that is not taken",
			config: prjSource + `locals { a = true ? "" : file("missing.txt") }`,
		},
		{
			// The embedded library did not evaluate the inputs.
			name:   "inputs",
			config: prjSource + `inputs = { a = file("missing.txt") }`,
		},
		{
			// Terramate does not run it, so it does not know that it fails.
			name:   "local whose command fails",
			config: prjSource + `locals { a = run_cmd("false") }`,
		},
		{
			name:   "local that calls a function not known to Terramate",
			config: prjSource + `locals { a = function_of_the_future() }`,
		},
		{
			// Terragrunt 1.0.0 and later evaluate it.
			name: "local that refers to a dependency",
			config: prjSource + `dependency "a" {
  config_path = "../a"
}
locals {
  b = dependency.a.outputs.b
}
`,
		},
		{
			// Terragrunt 1.2.4 does not evaluate an include that it does
			// not merge.
			name: "local of an included file that is not merged",
			config: prjSource + `include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "no_merge"
}
`,
			root: `locals { a = file("missing.txt") }`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				`f:a/terragrunt.hcl:` + prjSource,
				`f:root.hcl:` + tc.root,
				`f:cfg/cfg.hcl:` + includeRoot,
				`f:app/terragrunt.hcl:` + tc.config,
			})
			for _, trackDependencies := range []bool{false, true} {
				_, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"),
					"terragrunt.hcl", trackDependencies)
				if tc.wantErr == "" {
					assert.NoError(t, err)
					assert.IsTrue(t, isModule, "the configuration is a module")
					continue
				}
				assert.IsTrue(t, err != nil && strings.Contains(err.Error(), tc.wantErr),
					"trackDependencies %t: want an error that has %q, got %v", trackDependencies, tc.wantErr, err)
			}
		})
	}
}

// In the JSON syntax, a block that no fact comes from is an attribute.
func TestExtractorFailsOnAValueThatNoFactNeedsInJSON(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		config  string
		wantErr bool
	}{
		{
			name:    "exclude",
			config:  `"exclude": {"if": "${file(\"missing.txt\")}", "actions": ["all"]}`,
			wantErr: true,
		},
		{
			name: "errors",
			config: `"errors": {"retry": {"a": {"retryable_errors": ["${file(\"missing.txt\")}"],` +
				` "max_attempts": 1, "sleep_interval_sec": 1}}}`,
			wantErr: true,
		},
		{
			name:    "locals",
			config:  `"locals": {"a": "${file(\"missing.txt\")}"}`,
			wantErr: true,
		},
		{
			name:   "exclude that does not fail",
			config: `"exclude": {"if": false, "actions": ["all"]}`,
		},
		{
			name:   "inputs",
			config: `"inputs": {"a": "${file(\"missing.txt\")}"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				`f:app/terragrunt.hcl.json:{"terraform": {"source": "https://some.etc/prj"}, ` + tc.config + `}`,
			})
			_, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl.json", false)
			if tc.wantErr {
				assert.IsTrue(t, err != nil && strings.Contains(err.Error(), "missing.txt"),
					"want an error that names missing.txt, got %v", err)
				return
			}
			assert.NoError(t, err)
			assert.IsTrue(t, isModule, "the configuration is a module")
		})
	}
}

// A file that fails on its own is no error if a module includes it, or reads
// or locates it to load: it is then a part of that module. Its functions can
// need the directory of the module. A file that only the inputs read is not.
func TestScanModulesWithAFileThatFailsOnItsOwn(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		config      string
		autoinclude string
		wantErr     bool
	}{
		{
			name: "included",
			config: `include "root" {
  path = find_in_parent_folders("terragrunt.hcl")
}
`,
		},
		{
			name:   "located by a local",
			config: `locals { root = dirname(find_in_parent_folders("terragrunt.hcl")) }`,
		},
		{
			name:   "read by a local",
			config: `locals { root = file("../../terragrunt.hcl") }`,
		},
		{
			name:   "included by a configuration that a local reads",
			config: `locals { cfg = read_terragrunt_config("../cfg/cfg.hcl") }`,
		},
		{
			name:   "included by a configuration that another one reads",
			config: `locals { cfg = read_terragrunt_config("../cfg/outer.hcl") }`,
		},
		{
			name:   "read by a local at a path that a command gives",
			config: `locals { root = file(run_cmd("echo", "-n", "../../terragrunt.hcl")) }`,
		},
		{
			name: "read by a local at a path that the command of another local gives",
			config: `locals {
  up   = run_cmd("echo", "-n", "../..")
  root = file("${local.up}/terragrunt.hcl")
}
`,
		},
		{
			name:   "read by a local that catches the error at a path that a command gives",
			config: `locals { root = try(read_terragrunt_config(run_cmd("echo", "-n", "../../terragrunt.hcl")), null) }`,
		},
		{
			name: "read by a block at a path that a command gives",
			config: `exclude {
  if      = file(run_cmd("echo", "-n", "../../terragrunt.hcl")) == ""
  actions = ["all"]
}
`,
		},
		{
			name:   "included by a configuration that a local reads at a path that a command gives",
			config: `locals { cfg = read_terragrunt_config(run_cmd("echo", "-n", "../cfg/cfg.hcl")) }`,
		},
		{
			name:        "read by a local of the autoinclude",
			autoinclude: `locals { root = file("../../terragrunt.hcl") }`,
		},
		{
			name:    "read by the inputs",
			config:  `inputs = { root = file("../../terragrunt.hcl") }`,
			wantErr: true,
		},
		{
			name:    "read by the inputs at a path that a command gives",
			config:  `inputs = { root = file(run_cmd("echo", "-n", "../../terragrunt.hcl")) }`,
			wantErr: true,
		},
		{
			name:    "included by a configuration that the inputs read",
			config:  `inputs = { name = read_terragrunt_config("../cfg/cfg.hcl").locals.name }`,
			wantErr: true,
		},
		{
			name:    "not read",
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			layout := []string{
				`f:prj/terragrunt.hcl:locals { env = find_in_parent_folders("env.hcl") }`,
				`f:prj/dev/env.hcl:`,
				`f:prj/dev/cfg/cfg.hcl:include "root" {
  path = "../../terragrunt.hcl"
}

locals {
  name = "cfg"
}
`,
				`f:prj/dev/cfg/outer.hcl:locals { cfg = read_terragrunt_config("cfg.hcl") }`,
				"f:prj/dev/app/terragrunt.hcl:" + prjSource + tc.config,
			}
			if tc.autoinclude != "" {
				layout = append(layout, "f:prj/dev/app/terragrunt.autoinclude.hcl:"+tc.autoinclude)
			}
			s.BuildTree(layout)
			modules, err := tg.ScanModules(s.RootDir(), project.NewPath("/"), true)
			if tc.wantErr {
				assert.IsTrue(t, err != nil && strings.Contains(err.Error(), "env.hcl"),
					"want an error that names env.hcl, got %v", err)
				return
			}
			assert.NoError(t, err)
			assert.EqualInts(t, 1, len(modules))
			assert.EqualStrings(t, "/prj/dev/app", modules[0].Path.String())
		})
	}
}

// An include that is not exposed has no values. Terragrunt fails on a
// reference to its values in every verified version: the variable include
// of an include without label is null, and a labeled include is missing
// from it. A source or a dependency built from it is an error, not a value
// that Terramate does not know. try catches the failure, and the include as
// a whole is null.
func TestExtractorLoadsAnIncludeWhoseExposeIsNotKnown(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		expose string
		// wantErr tells that the load fails, as Terragrunt fails on the
		// value.
		wantErr bool
	}{
		{
			name:   "expose that the working directory gives",
			expose: `get_working_dir() != ""`,
		},
		{
			name:   "expose that a function not known to Terramate gives",
			expose: `function_of_the_future()`,
		},
		{
			name:    "expose that fails",
			expose:  `tobool("maybe")`,
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.New(t)
			s.BuildTree([]string{
				`f:root.hcl:locals {
  name = "doc"
}
`,
				`f:app/terragrunt.hcl:include "root" {
  path   = find_in_parent_folders("root.hcl")
  expose = ` + tc.expose + `
}
` + prjSource + `
locals {
  doc = file("${include.root.locals.name}.txt")
}
`,
			})
			mod, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", false)
			if tc.wantErr {
				assert.Error(t, err, "the load must fail on the expose")
				return
			}
			assert.NoError(t, err)
			assert.IsTrue(t, isModule, "the configuration is a module")
			assert.EqualStrings(t, "https://some.etc/prj", mod.Source)
			assert.IsTrue(t, slices.Contains(mod.DependsOn, project.NewPath("/root.hcl")),
				"the module does not depend on /root.hcl, only on %v", mod.DependsOn)
			// Whether the include is exposed is not known, so the values
			// of the include are not known.
			assert.EqualInts(t, 1, len(mod.UndeterminedReads), "undetermined reads: %+v", mod.UndeterminedReads)
			assert.IsTrue(t, strings.Contains(mod.UndeterminedReads[0].Reason, "cannot determine include.expose"),
				"the reason %q does not tell about include.expose", mod.UndeterminedReads[0].Reason)
		})
	}
}

func TestExtractorFailsOnAnIncludeThatIsNotExposed(t *testing.T) {
	t.Parallel()

	const bareInclude = `include {
  path = find_in_parent_folders("root.hcl")
}
`
	const labeledInclude = `include "root" {
  path = find_in_parent_folders("root.hcl")
}
`

	for _, tc := range []struct {
		name   string
		config string
		// wantSource is the source of /app, if it loads.
		wantSource string
	}{
		{
			name: "source of an include without label",
			config: bareInclude + `
terraform {
  source = "https://some.etc/${include.locals.name}"
}
`,
		},
		{
			name: "local of an include without label",
			config: bareInclude + `
locals {
  name = include.locals.name
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
		},
		{
			name: "config_path of an include without label",
			config: bareInclude + prjSource + `
dependency "vpc" {
  config_path  = "../${include.locals.name}"
  skip_outputs = true
}
`,
		},
		{
			name: "local of a labeled include",
			config: labeledInclude + `
locals {
  name = include.root.locals.name
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
		},
		{
			name: "try of an include without label",
			config: bareInclude + `
terraform {
  source = "https://some.etc/${try(include.locals.name, "fallback")}"
}
`,
			wantSource: "https://some.etc/fallback",
		},
		{
			name: "include without label as a whole",
			config: bareInclude + `
terraform {
  source = "https://some.etc/${jsonencode(include)}"
}
`,
			wantSource: "https://some.etc/null",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				`f:root.hcl:locals { name = "vpc" }`,
				`f:vpc/terragrunt.hcl:` + prjSource,
				`f:app/terragrunt.hcl:` + tc.config,
			})
			for _, trackDependencies := range []bool{false, true} {
				mod, _, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"),
					"terragrunt.hcl", trackDependencies)
				if tc.wantSource != "" {
					assert.NoError(t, err, "trackDependencies %t", trackDependencies)
					assert.EqualStrings(t, tc.wantSource, mod.Source, "trackDependencies %t", trackDependencies)
					continue
				}
				assert.Error(t, err, "trackDependencies %t: loaded a module with the source %q",
					trackDependencies, moduleSource(mod))
			}
		})
	}
}

// Terramate passes its own environment to Terragrunt, with the variables
// of terramate.config.run.env, and the command line of Terragrunt can set
// feature flags.
func TestExtractorLoadsAModuleInTheEnvironmentOfTerragrunt(t *testing.T) {
	t.Parallel()

	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		`f:dev.txt:dev`,
		`f:prod.txt:prod`,
		`f:qa.txt:qa`,
		`f:app/terragrunt.hcl:feature "env" {
  default = "dev"
}

locals {
  region = get_env("TM_TEST_TG_REGION", "eu")
  data   = file("../${feature.env.value}.txt")
}

terraform {
  source = "https://some.etc/${local.region}"
}
`,
	})
	dir := project.NewPath("/app")
	load := func(env tg.Env) *tg.Module {
		t.Helper()
		mod, _, err := tg.LoadModuleWithEnv(s.RootDir(), dir, "terragrunt.hcl", false, env)
		assert.NoError(t, err)
		return mod
	}

	mod := load(tg.Env{})
	assert.EqualStrings(t, "https://some.etc/eu", mod.Source)
	assert.EqualStrings(t, "/dev.txt", strings.Join(mod.DependsOn.Strings(), ","))
	assert.EqualStrings(t,
		"TERRAGRUNT_FEATURE,TERRAGRUNT_SOURCE,TERRAGRUNT_SOURCE_MAP,TG_FEATURE,TG_SOURCE,TG_SOURCE_MAP,TM_TEST_TG_REGION",
		strings.Join(mod.Env, ","))
	assert.IsTrue(t, !mod.RunsCommands, "the module runs no command")

	mod = load(tg.Env{Vars: map[string]string{"TM_TEST_TG_REGION": "us", "TG_FEATURE": "env=prod"}})
	assert.EqualStrings(t, "https://some.etc/us", mod.Source)
	assert.EqualStrings(t, "/prod.txt", strings.Join(mod.DependsOn.Strings(), ","))

	// Since Terragrunt 1.2, the feature flags of the command line replace the
	// ones of the environment.
	mod = load(tg.Env{
		Vars:     map[string]string{"TG_FEATURE": "env=prod"},
		Features: []string{"env=qa"},
	})
	assert.EqualStrings(t, "/qa.txt", strings.Join(mod.DependsOn.Strings(), ","))
}

// The Terragrunt versions that fail on a configuration look up environment
// variables and run commands too. In another environment they can load it,
// with other facts, so the module keeps what they look up and run.
func TestExtractorKeepsTheLookupsOfVersionsThatFail(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	assert.NoError(t, err)

	for _, tc := range []struct {
		name         string
		layout       []string
		env          tg.Env
		wantSource   string
		wantEnv      string
		wantCommands bool
	}{
		{
			name: "autoinclude file that fails on a file named by a variable",
			layout: []string{
				`f:app/terragrunt.hcl:` + prjSource,
				`f:app/terragrunt.autoinclude.hcl:terraform {
  source = file(get_env("TM_TEST_TG_MODULE_FILE", "missing.txt"))
}
`,
			},
			wantSource: "https://some.etc/prj",
			wantEnv:    "TM_TEST_TG_MODULE_FILE",
		},
		{
			name: "autoinclude file that fails on a file named by a command",
			layout: []string{
				`f:app/terragrunt.hcl:` + prjSource,
				fmt.Sprintf(`f:app/terragrunt.autoinclude.hcl:terraform {
  source = file(run_cmd("--terragrunt-quiet", %q, %q, "TM_TEST_TG_CMD_FILE"))
}
`, filepath.ToSlash(exe), envSpyCommand),
			},
			env:          tg.Env{Vars: map[string]string{"TM_TEST_TG_CMD_FILE": "missing.txt"}},
			wantSource:   "https://some.etc/prj",
			wantCommands: true,
		},
		{
			// Terragrunt 0.82.0 merges the feature flags of the environment
			// into the ones of the command line, so it looks up another
			// variable.
			name: "feature flags of the environment that fail on a file named by a variable",
			layout: []string{
				`f:app/dev.txt:https://some.etc/dev`,
				`f:app/terragrunt.hcl:feature "env" {
  default = "dev"
}

terraform {
  source = file(get_env("TM_TEST_TG_FILE_${upper(feature.env.value)}", "${feature.env.value}.txt"))
}
`,
			},
			env: tg.Env{
				Vars:     map[string]string{"TG_FEATURE": "env=bad"},
				Features: []string{"other=1"},
			},
			wantSource: "https://some.etc/dev",
			wantEnv:    "TM_TEST_TG_FILE_BAD",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree(tc.layout)

			mod, isModule, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/app"),
				"terragrunt.hcl", false, tc.env)
			assert.NoError(t, err)
			assert.IsTrue(t, isModule)
			assert.EqualStrings(t, tc.wantSource, mod.Source)
			if tc.wantEnv != "" {
				assert.IsTrue(t, slices.Contains(mod.Env, tc.wantEnv),
					"%s is not in the environment of the module: %v", tc.wantEnv, mod.Env)
			}
			assert.IsTrue(t, mod.RunsCommands == tc.wantCommands,
				"the module runs commands: %t, want %t", mod.RunsCommands, tc.wantCommands)
		})
	}
}

// get_terragrunt_source_cli_flag returns an empty string, as the embedded
// Terragrunt library did for Terramate, whatever TG_SOURCE and the deprecated
// TERRAGRUNT_SOURCE set.
func TestExtractorTakesNoSourceFlagFromTheEnvironment(t *testing.T) {
	t.Parallel()

	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		`f:default/main.tf:# default`,
		`f:mods/main.tf:# mods`,
		`f:mirror/main.tf:# mirror`,
		`f:app/terragrunt.hcl:` + prjSource + `
locals {
  flag = get_terragrunt_source_cli_flag()
}

inputs = {
  doc = file("${local.flag == "" ? "../default" : local.flag}/main.tf")
}
`,
	})

	type testcase struct {
		name string
		vars map[string]string
	}
	for _, tc := range []testcase{
		{name: "no flag"},
		{name: "flag", vars: map[string]string{"TG_SOURCE": "../mods"}},
		{name: "deprecated flag", vars: map[string]string{"TERRAGRUNT_SOURCE": "../mirror"}},
		{name: "both flags", vars: map[string]string{"TG_SOURCE": "../mods", "TERRAGRUNT_SOURCE": "../mirror"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mod, _, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", false,
				tg.Env{Vars: tc.vars})
			assert.NoError(t, err)
			assert.EqualStrings(t, "/default/main.tf", strings.Join(mod.DependsOn.Strings(), ","))
		})
	}
}

// Terragrunt 0.88.0 and later take only the feature flags of the command
// line if it sets any. Terragrunt 0.82.0 merges them into the ones of the
// environment. A change that changes the module in either version must
// change it.
func TestExtractorTakesFeatureFlagsAsEveryTerragruntVersion(t *testing.T) {
	t.Parallel()

	const flags = `feature "a" {
  default = false
}

feature "b" {
  default = false
}
`
	const readsFiles = flags + `
locals {
  a = file("../a-${feature.a.value}.txt")
  b = file("../b-${feature.b.value}.txt")
}
`
	type testcase struct {
		name     string
		config   string
		vars     map[string]string
		features []string
		// trackDeps tracks the dependencies as change triggers.
		trackDeps bool

		wantIsModule  bool
		wantSource    string
		wantDependsOn project.Paths
		wantAfter     project.Paths
		// wantDisagree tells if the versions disagree on something that
		// cannot be combined.
		wantDisagree bool
	}

	for _, tc := range []testcase{
		{
			name:          "file that a flag of TG_FEATURE selects",
			config:        readsFiles + prjSource,
			vars:          map[string]string{"TG_FEATURE": "a=true"},
			features:      []string{"b=true"},
			wantIsModule:  true,
			wantSource:    "https://some.etc/prj",
			wantDependsOn: paths("/a-false.txt", "/a-true.txt", "/b-true.txt"),
		},
		{
			name:          "file that a flag of TERRAGRUNT_FEATURE selects",
			config:        readsFiles + prjSource,
			vars:          map[string]string{"TERRAGRUNT_FEATURE": "a=true"},
			features:      []string{"b=true"},
			wantIsModule:  true,
			wantSource:    "https://some.etc/prj",
			wantDependsOn: paths("/a-false.txt", "/a-true.txt", "/b-true.txt"),
		},
		{
			// The command line wins in all versions.
			name:          "flag that the command line and TG_FEATURE set",
			config:        readsFiles + prjSource,
			vars:          map[string]string{"TG_FEATURE": "a=true"},
			features:      []string{"a=false", "b=true"},
			wantIsModule:  true,
			wantSource:    "https://some.etc/prj",
			wantDependsOn: paths("/a-false.txt", "/b-true.txt"),
		},
		{
			name:          "feature flags of the command line only",
			config:        readsFiles + prjSource,
			features:      []string{"b=true"},
			wantIsModule:  true,
			wantSource:    "https://some.etc/prj",
			wantDependsOn: paths("/a-false.txt", "/b-true.txt"),
		},
		{
			name: "source that a flag of TG_FEATURE selects",
			config: flags + `
terraform {
  source = "https://some.etc/${feature.a.value}"
}
`,
			vars:         map[string]string{"TG_FEATURE": "a=true"},
			features:     []string{"b=true"},
			wantIsModule: true,
			wantSource:   "https://some.etc/false",
			wantDisagree: true,
		},
		{
			name: "module that a flag of TG_FEATURE makes no module",
			config: flags + `
terraform {
  source = feature.a.value ? null : "https://some.etc/prj"
}
`,
			vars:         map[string]string{"TG_FEATURE": "a=true"},
			features:     []string{"b=true"},
			wantIsModule: true,
			wantSource:   "https://some.etc/prj",
			wantDisagree: true,
		},
		{
			name: "configuration that a flag of TG_FEATURE makes a module",
			config: flags + `
terraform {
  source = feature.a.value ? "https://some.etc/prj" : null
}
`,
			vars:         map[string]string{"TG_FEATURE": "a=true"},
			features:     []string{"b=true"},
			wantIsModule: true,
			wantSource:   "https://some.etc/prj",
			wantDisagree: true,
		},
		{
			// A configuration that one version loads is loaded.
			name: "configuration that fails with a flag of TG_FEATURE",
			config: flags + `
terraform {
  source = feature.a.value ? run_cmd("--terragrunt-global-cache", "--terragrunt-no-cache", "echo", "x") : "https://some.etc/prj"
}
`,
			vars:         map[string]string{"TG_FEATURE": "a=true"},
			features:     []string{"b=true"},
			wantIsModule: true,
			wantSource:   "https://some.etc/prj",
			wantDisagree: true,
		},
		{
			// The dependency does not order the module, so that the
			// dependencies of different versions form no cycle.
			name: "dependency that a flag of TG_FEATURE enables",
			config: flags + prjSource + `
dependency "x" {
  config_path = "../x"
  enabled     = feature.a.value
}
`,
			vars:          map[string]string{"TG_FEATURE": "a=true"},
			features:      []string{"b=true"},
			trackDeps:     true,
			wantIsModule:  true,
			wantSource:    "https://some.etc/prj",
			wantDependsOn: paths("/x"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				`f:a-false.txt:a`,
				`f:a-true.txt:a`,
				`f:b-false.txt:b`,
				`f:b-true.txt:b`,
				`f:x/terragrunt.hcl:` + prjSource,
				`f:app/terragrunt.hcl:` + tc.config,
			})
			env := tg.Env{Vars: tc.vars, Features: tc.features}
			mod, isModule, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", tc.trackDeps, env)
			assert.NoError(t, err)
			assert.IsTrue(t, isModule == tc.wantIsModule, "is module: want %t, got %t", tc.wantIsModule, isModule)
			if !isModule {
				return
			}
			assert.EqualStrings(t, tc.wantSource, mod.Source)
			assert.EqualStrings(t, strings.Join(tc.wantDependsOn.Strings(), ","), strings.Join(mod.DependsOn.Strings(), ","))
			assert.EqualStrings(t, strings.Join(tc.wantAfter.Strings(), ","), strings.Join(mod.After.Strings(), ","))
			disagree := false
			for _, read := range mod.UndeterminedReads {
				disagree = disagree || strings.Contains(read.Reason, "Terragrunt versions disagree")
			}
			assert.IsTrue(t, disagree == tc.wantDisagree,
				"versions disagree: want %t, got the undetermined reads %v", tc.wantDisagree, mod.UndeterminedReads)
			if tc.vars != nil {
				assert.IsTrue(t, slices.Contains(mod.Env, "TG_FEATURE") && slices.Contains(mod.Env, "TERRAGRUNT_FEATURE"),
					"the module looks up the feature flags of the environment, got %v", mod.Env)
			}
		})
	}
}

// TG_SOURCE and TG_SOURCE_MAP, and their deprecated names, redirect the
// source of a module. A local source that they redirect to is a local module
// whose changes change the module.
func TestExtractorRedirectsTheSourceInTheEnvironment(t *testing.T) {
	t.Parallel()

	const (
		repo      = "git::https://example.invalid/org/mods.git"
		gitSource = repo + "//app?ref=v1"
	)
	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		`f:mods/main.tf:# root`,
		`f:mods/app/main.tf:# app`,
		`f:mods/mods/main.tf:# mods`,
		`f:mirror/app/main.tf:# mirror`,
		`f:app/terragrunt.hcl:terraform {
  source = "` + gitSource + `"
}
`,
		`f:no-subdir/terragrunt.hcl:terraform {
  source = "` + repo + `?ref=v1"
}
`,
		`f:flagged/terragrunt.hcl:feature "env" {
  default = "dev"
}

terraform {
  source = feature.env.value == "none" ? null : "` + gitSource + `"
}
`,
	})

	// The names of environment variables are case-insensitive on Windows.
	foldedSource := gitSource
	// A backslash separates the parts of a path on Windows only.
	// A redirected local source that does not exist stays absolute, as an
	// absolute source that does not exist does: change detection does not
	// take it for a local source.
	backslashSource := []string{"app", `..\missing\app`}
	if runtime.GOOS == "windows" {
		foldedSource = "../mods"
		backslashSource = []string{"missing", "app"}
	}

	type testcase struct {
		name       string
		dir        string
		vars       map[string]string
		features   []string
		wantSource string
		// wantAbsSource is the path below the root of an absolute source.
		wantAbsSource []string
		wantReason    string
	}
	for _, tc := range []testcase{
		{
			name:       "no redirection",
			wantSource: gitSource,
		},
		{
			name:       "source map",
			vars:       map[string]string{"TG_SOURCE_MAP": repo + "=../mods"},
			wantSource: "../mods/app",
		},
		{
			name:       "deprecated source map",
			vars:       map[string]string{"TERRAGRUNT_SOURCE_MAP": repo + "=../mods"},
			wantSource: "../mods/app",
		},
		{
			name: "source map with several entries",
			vars: map[string]string{
				"TG_SOURCE_MAP": "git::https://other.invalid/x.git=../mirror, " + repo + " = ../mods/ ,",
			},
			wantSource: "../mods/app",
		},
		{
			name: "both source maps",
			vars: map[string]string{
				"TG_SOURCE_MAP":         repo + "=../mods",
				"TERRAGRUNT_SOURCE_MAP": repo + "=../mirror",
			},
			wantSource: "../mirror/app",
		},
		{
			name: "both source maps with other URLs",
			vars: map[string]string{
				"TG_SOURCE_MAP":         "git::https://other.invalid/x.git=../mirror",
				"TERRAGRUNT_SOURCE_MAP": repo + "=../mods",
			},
			wantSource: "../mods/app",
		},
		{
			name:       "source map to an absolute path",
			vars:       map[string]string{"TG_SOURCE_MAP": repo + "=" + filepath.Join(s.RootDir(), "mirror")},
			wantSource: "../mirror/app",
		},
		{
			// The module name of the URL is the subdirectory.
			name:       "source map of a source without subdirectory",
			dir:        "no-subdir",
			vars:       map[string]string{"TG_SOURCE_MAP": repo + "=../mods"},
			wantSource: "../mods/mods",
		},
		{
			name:       "source map of other URLs",
			vars:       map[string]string{"TG_SOURCE_MAP": repo + "?ref=v1=../mods,git::https://example.invalid/org=../mods"},
			wantSource: gitSource,
		},
		{
			name:       "source map to a remote source",
			vars:       map[string]string{"TG_SOURCE_MAP": repo + "=git::https://mirror.invalid/mods.git"},
			wantSource: "git::https://mirror.invalid/mods.git//app",
		},
		{
			// The source replaces the source of the module as a whole.
			name:       "source",
			vars:       map[string]string{"TG_SOURCE": "../mods"},
			wantSource: "../mods",
		},
		{
			name:       "deprecated source",
			vars:       map[string]string{"TERRAGRUNT_SOURCE": "../mirror"},
			wantSource: "../mirror",
		},
		{
			// Terragrunt takes a source that names no remote location as
			// a local path, whether or not it exists.
			name:          "source that does not exist",
			vars:          map[string]string{"TG_SOURCE": "../missing/app"},
			wantAbsSource: []string{"missing", "app"},
		},
		{
			name:          "source without a leading dot that does not exist",
			vars:          map[string]string{"TG_SOURCE": "missing/app"},
			wantAbsSource: []string{"app", "missing", "app"},
		},
		{
			name:          "source like a host name that does not exist",
			vars:          map[string]string{"TG_SOURCE": "example.invalid/app"},
			wantAbsSource: []string{"app", "example.invalid", "app"},
		},
		{
			name:          "source with backslashes that does not exist",
			vars:          map[string]string{"TG_SOURCE": `..\missing\app`},
			wantAbsSource: backslashSource,
		},
		{
			name:       "GitHub source",
			vars:       map[string]string{"TG_SOURCE": "github.com/org/mods//app"},
			wantSource: "github.com/org/mods//app",
		},
		{
			// Terragrunt 0.82.0 takes the feature flags differently, so
			// the module is also loaded as it does.
			name: "source map with feature flags of the environment and the command line",
			dir:  "flagged",
			vars: map[string]string{
				"TG_SOURCE_MAP": repo + "=../mods",
				"TG_FEATURE":    "env=prod",
			},
			features:   []string{"env=qa"},
			wantSource: "../mods/app",
		},
		{
			name:       "source named in another case",
			vars:       map[string]string{"tg_source": "../mods"},
			wantSource: foldedSource,
		},
		{
			name:       "both sources",
			vars:       map[string]string{"TG_SOURCE": "../mods", "TERRAGRUNT_SOURCE": "../mirror"},
			wantSource: "../mods",
		},
		{
			name:       "empty source",
			vars:       map[string]string{"TG_SOURCE": "", "TERRAGRUNT_SOURCE": "../mirror"},
			wantSource: "../mirror",
		},
		{
			name:       "source and source map",
			vars:       map[string]string{"TG_SOURCE": "../mirror//app", "TG_SOURCE_MAP": repo + "=../mods"},
			wantSource: "../mirror/app",
		},
		{
			name:       "source map that is not a list of pairs",
			vars:       map[string]string{"TG_SOURCE_MAP": repo},
			wantSource: gitSource,
			wantReason: "TG_SOURCE_MAP has the entry " + repo + ", which is not of the form URL=PATH",
		},
		{
			name:       "deprecated source map that is not a list of pairs",
			vars:       map[string]string{"TG_SOURCE": "../mods", "TERRAGRUNT_SOURCE_MAP": "../mods"},
			wantSource: gitSource,
			wantReason: "TERRAGRUNT_SOURCE_MAP has the entry ../mods, which is not of the form URL=PATH",
		},
		{
			name:       "source map to an empty path",
			vars:       map[string]string{"TG_SOURCE_MAP": repo + "="},
			wantSource: gitSource,
			wantReason: "TG_SOURCE_MAP maps " + repo + " to an empty path",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := tc.dir
			if dir == "" {
				dir = "app"
			}
			mod, isModule, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/"+dir),
				"terragrunt.hcl", false, tg.Env{Vars: tc.vars, Features: tc.features})
			assert.NoError(t, err)
			assert.IsTrue(t, isModule)
			wantSource := tc.wantSource
			if tc.wantAbsSource != nil {
				wantSource = filepath.Join(append([]string{s.RootDir()}, tc.wantAbsSource...)...)
			}
			assert.EqualStrings(t, wantSource, mod.Source)
			for _, name := range []string{"TERRAGRUNT_SOURCE", "TERRAGRUNT_SOURCE_MAP", "TG_SOURCE", "TG_SOURCE_MAP"} {
				assert.IsTrue(t, slices.Contains(mod.Env, name), "%s is not in the environment of the module: %v", name, mod.Env)
			}
			if tc.wantReason == "" {
				assert.EqualInts(t, 0, len(mod.UndeterminedReads), "undetermined reads: %v", mod.UndeterminedReads)
				return
			}
			assert.EqualInts(t, 1, len(mod.UndeterminedReads), "undetermined reads: %v", mod.UndeterminedReads)
			read := mod.UndeterminedReads[0]
			assert.EqualStrings(t, "cannot determine the source of the module: "+tc.wantReason, read.Reason)
			assert.EqualStrings(t, "terragrunt.hcl", filepath.Base(read.Range.Filename))
			assert.EqualInts(t, 2, read.Range.Start.Line)
		})
	}
}

// TG_SOURCE replaces the source of the module as a whole when Terragrunt
// runs the unit on its own. With run --all, Terragrunt appends the
// subdirectory of the source of the configuration to it, which is inside of
// it. Either way, the module is in TG_SOURCE, also when Terramate cannot
// determine the source of the configuration. The source map needs that
// source, so the source stays unknown with it, which fails the load as it
// did for the embedded Terragrunt library.
func TestExtractorRedirectsASourceThatIsNotKnown(t *testing.T) {
	t.Parallel()

	const repo = "git::https://example.invalid/org/mods.git"
	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		`f:mods/app/main.tf:# app`,
		`f:app/terragrunt.hcl:terraform {
  source = "` + repo + `//app?ref=${get_working_dir()}"
}
`,
	})

	const reason = "the working directory of Terragrunt is only known when Terragrunt runs"
	for _, tc := range []struct {
		name       string
		vars       map[string]string
		wantSource string
	}{
		{name: "no redirection"},
		{name: "source", vars: map[string]string{"TG_SOURCE": "../mods"}, wantSource: "../mods"},
		{name: "deprecated source", vars: map[string]string{"TERRAGRUNT_SOURCE": "../mods"}, wantSource: "../mods"},
		{name: "source map", vars: map[string]string{"TG_SOURCE_MAP": repo + "=../mods"}},
		{
			name: "source and source map that is not a list of pairs",
			vars: map[string]string{"TG_SOURCE": "../mods", "TG_SOURCE_MAP": repo},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mod, isModule, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/app"),
				"terragrunt.hcl", false, tg.Env{Vars: tc.vars})
			if tc.wantSource == "" {
				assert.IsTrue(t, err != nil && strings.Contains(err.Error(), reason),
					"want an error that tells %q, got %v", reason, err)
				return
			}
			assert.NoError(t, err)
			assert.IsTrue(t, isModule)
			assert.EqualStrings(t, tc.wantSource, mod.Source)
			for _, name := range []string{"TERRAGRUNT_SOURCE", "TERRAGRUNT_SOURCE_MAP", "TG_SOURCE", "TG_SOURCE_MAP"} {
				assert.IsTrue(t, slices.Contains(mod.Env, name), "%s is not in the environment of the module: %v", name, mod.Env)
			}
		})
	}
}

func TestExtractorRunsCommandsInTheEnvironmentOfTerragrunt(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	assert.NoError(t, err)
	const envVar = "TM_TEST_TG_CMD_REGION"

	for _, option := range []string{"", "--terragrunt-global-cache", "--terragrunt-no-cache"} {
		t.Run("option "+option, func(t *testing.T) {
			t.Parallel()
			args := fmt.Sprintf("%q, %q, %q", filepath.ToSlash(exe), envSpyCommand, envVar)
			if option != "" {
				args = fmt.Sprintf("%q, %s", option, args)
			}
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				`f:app/terragrunt.hcl:terraform {
  source = "https://some.etc/${run_cmd(` + args + `)}"
}
`,
			})
			load := func(env tg.Env) string {
				t.Helper()
				mod, _, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", false, env)
				assert.NoError(t, err)
				assert.IsTrue(t, mod.RunsCommands, "the module runs a command")
				return mod.Source
			}
			region := func(name string) tg.Env {
				return tg.Env{Vars: map[string]string{envVar: name}}
			}

			// The extractor is shared, so the results of a command are kept
			// across the loads. A command must still see the environment
			// of each load.
			assert.EqualStrings(t, "https://some.etc/eu", load(region("eu")))
			assert.EqualStrings(t, "https://some.etc/us", load(region("us")))
			assert.EqualStrings(t, "https://some.etc/eu", load(region("eu")))
			assert.EqualStrings(t, "https://some.etc/", load(tg.Env{}))
		})
	}
}

func TestExtractorFindsCommandsInThePathOfTheEnvironment(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("the command is a shell script")
	}

	// The command is only in the PATH of the environment that Terragrunt
	// runs in, not in the PATH of the tests. Terragrunt finds it there.
	const command = "tm-test-tg-choose-source"
	bin := t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(bin, command), []byte("#!/bin/sh\necho prj\n"), 0o700))

	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		`f:app/terragrunt.hcl:terraform {
  source = "https://some.etc/${run_cmd("` + command + `")}"
}
`,
	})
	load := func(env tg.Env) (*tg.Module, error) {
		mod, _, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", false, env)
		return mod, err
	}

	mod, err := load(tg.Env{Vars: map[string]string{"PATH": bin}})
	assert.NoError(t, err)
	assert.EqualStrings(t, "https://some.etc/prj", mod.Source)

	// Without a PATH in the environment, the PATH of the tests is the one
	// that Terragrunt has, and the command is not in it.
	_, err = load(tg.Env{})
	assert.IsTrue(t, err != nil, "the command is not in the PATH of the tests")
}

func TestExtractorExpandsTheHomeDirectoryOfTerragrunt(t *testing.T) {
	t.Parallel()

	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		`f:home1/x.txt:one`,
		`f:home2/x.txt:two`,
		`f:app/~/z.txt:z`,
		`f:app/terragrunt.hcl:terraform {
  source = "https://some.etc/${trimspace(file("~/x.txt"))}/${fileexists("~/x.txt")}/${join(",", fileset("~", "*.txt"))}?dir=${pathexpand("~/y")}"
}
`,
	})
	load := func(home string) *tg.Module {
		t.Helper()
		env := tg.Env{Vars: map[string]string{"HOME": filepath.Join(s.RootDir(), home)}}
		mod, _, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", false, env)
		assert.NoError(t, err)
		return mod
	}

	// OpenTofu expands ~ in the paths of its file functions, but not in
	// the path of fileset, which stays relative to the module.
	source := func(text, home string) string {
		return "https://some.etc/" + text + "/true/z.txt?dir=" + filepath.Join(s.RootDir(), home, "y")
	}
	mod := load("home1")
	assert.EqualStrings(t, source("one", "home1"), mod.Source)
	assert.EqualStrings(t, "/app/~,/home1/x.txt", strings.Join(mod.DependsOn.Strings(), ","))
	assert.IsTrue(t, slices.Contains(mod.Env, "HOME"), "HOME is not in the environment of the module: %v", mod.Env)

	mod = load("home2")
	assert.EqualStrings(t, source("two", "home2"), mod.Source)
	assert.EqualStrings(t, "/app/~,/home2/x.txt", strings.Join(mod.DependsOn.Strings(), ","))
}

func TestExtractorRecordsTheFilesThatAreNotFound(t *testing.T) {
	t.Parallel()
	s := sandbox.New(t)
	s.BuildTree([]string{
		`f:root.hcl:locals {}`,
		`f:a/region.hcl:locals {}`,
		`f:a/terragrunt.hcl.json:{}`,
		`f:a/b/c/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "https://some.etc/prj"
}

locals {
  env    = try(read_terragrunt_config(find_in_parent_folders("env.hcl")), null)
  region = read_terragrunt_config(find_in_parent_folders("region.hcl"))
  parent = find_in_parent_folders()
}
`,
	})

	modules, err := tg.ScanModules(s.RootDir(), project.NewPath("/"), true)
	assert.NoError(t, err)
	assert.EqualInts(t, 1, len(modules))

	// The files in the folders that find_in_parent_folders looks at before
	// it finds one, or up to the root of the project if it finds none.
	// Without a name, it looks for both names of a configuration file.
	// The autoinclude files of the directories of the unit, of the files
	// that it includes and of the configurations that it reads, are not
	// found either.
	want := paths(
		"/a/b/c/terragrunt.autoinclude.hcl",
		"/a/b/env.hcl",
		"/a/b/region.hcl",
		"/a/b/root.hcl",
		"/a/b/terragrunt.hcl",
		"/a/b/terragrunt.hcl.json",
		"/a/env.hcl",
		"/a/root.hcl",
		"/a/terragrunt.autoinclude.hcl",
		"/a/terragrunt.hcl",
		"/env.hcl",
		"/terragrunt.autoinclude.hcl",
	)
	assert.EqualStrings(t, strings.Join(want.Strings(), "\n"), strings.Join(modules[0].Absent.Strings(), "\n"))
	assert.EqualStrings(t,
		strings.Join(paths("/a/region.hcl", "/a/terragrunt.hcl.json", "/root.hcl").Strings(), "\n"),
		strings.Join(modules[0].DependsOn.Strings(), "\n"))
}

func TestExtractorReportsWhereAReadIsNotDetermined(t *testing.T) {
	t.Parallel()
	s := sandbox.New(t)
	s.BuildTree([]string{
		`f:mod/terragrunt.hcl:` + prjSource + `
inputs = {
  doc = file("${dependency.b.outputs.dir}/doc.txt")
}
`,
	})

	modules, err := tg.ScanModules(s.RootDir(), project.NewPath("/"), true)
	assert.NoError(t, err)
	assert.EqualInts(t, 1, len(modules))
	assert.EqualInts(t, 1, len(modules[0].UndeterminedReads))

	rng := modules[0].UndeterminedReads[0].Range
	assert.EqualStrings(t, filepath.Join(s.RootDir(), "mod", "terragrunt.hcl"), rng.Filename)
	assert.EqualInts(t, 6, rng.Start.Line)
}

func TestExtractorRunsCommandsOnlyWhenNeeded(t *testing.T) {
	t.Parallel()

	type testcase struct {
		name   string
		config string
		// root is the configuration that config includes, if any.
		root string
		// files are more files of the project. They can have commands too.
		files []string
		// wantRan tells which of the commands of the configurations are
		// expected to run.
		wantRan []bool
		// wantDependsOn are files that the module must depend on.
		wantDependsOn []string
		// wantUndetermined is the number of reads that are not determined.
		wantUndetermined int
		// wantReason is part of the reason of each read that is not
		// determined.
		wantReason string
	}

	const includeRoot = `include "root" {
  path   = find_in_parent_folders("root.hcl")
  expose = true
}
`

	for _, tc := range []testcase{
		{
			name: "command that the source depends on",
			config: `locals {
  name = %[1]s
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
			wantRan: []bool{true},
		},
		{
			name: "command that no fact depends on",
			config: prjSource + `
locals {
  unused = %[1]s
}

inputs = {
  name = %[2]s
}
`,
			wantRan: []bool{false, false},
		},
		{
			// Terragrunt runs the command, so the path is known.
			name: "command that the path of a read file depends on",
			config: prjSource + `
inputs = {
  doc = try(file("${%[1]s}.txt"), "")
}
`,
			wantRan:       []bool{true},
			wantDependsOn: []string{"/mod/prj.txt"},
		},
		{
			name:  "command of a local that the path of a read file depends on",
			files: []string{`f:data/prj.txt:prj`},
			config: prjSource + `
locals {
  name = %[1]s
  data = file("../data/${local.name}.txt")
}
`,
			wantRan:       []bool{true},
			wantDependsOn: []string{"/data/prj.txt"},
		},
		{
			name: "commands of locals that the paths of the other reading functions depend on",
			files: []string{
				`f:cfg/prj.hcl:locals {}`,
				`f:vars/prj.tfvars:x = 1`,
				`f:prj.hcl:locals {}`,
			},
			config: prjSource + `
locals {
  name   = %[1]s
  global = %[2]s
  cfg    = read_terragrunt_config("../cfg/${local.name}.hcl")
  vars   = read_tfvars_file("../vars/${local.name}.tfvars")
  root   = find_in_parent_folders("${local.global}.hcl")
}
`,
			wantRan:       []bool{true, true},
			wantDependsOn: []string{"/cfg/prj.hcl", "/vars/prj.tfvars", "/prj.hcl"},
		},
		{
			name:  "command that the collection of a for expression that reads files depends on",
			files: []string{`f:data/prj.txt:prj`},
			config: prjSource + `
locals {
  files = [for name in split(",", %[1]s) : file("../data/${name}.txt")]
}
`,
			wantRan:       []bool{true},
			wantDependsOn: []string{"/data/prj.txt"},
		},
		{
			name:  "command that the collection of a template loop that reads files depends on",
			files: []string{`f:data/prj.txt:prj`},
			config: prjSource + `
locals {
  files = "%%{ for name in [%[1]s] }${file("../data/${name}.txt")}%%{ endfor }"
}
`,
			wantRan:       []bool{true},
			wantDependsOn: []string{"/data/prj.txt"},
		},
		{
			name:  "command that the condition of a for expression that reads files depends on",
			files: []string{`f:data/prj.txt:prj`},
			config: prjSource + `
locals {
  files = [for name in ["prj"] : file("../data/${name}.txt") if %[1]s == "prj"]
}
`,
			wantRan:       []bool{true},
			wantDependsOn: []string{"/data/prj.txt"},
		},
		{
			name:  "command of an include that the path of a read file of the include depends on",
			files: []string{`f:data/prj.txt:prj`},
			root: `locals {
  name = %[1]s
  data = file("${get_parent_terragrunt_dir()}/data/${local.name}.txt")
}
`,
			config: prjSource + `
include "root" {
  path = find_in_parent_folders("root.hcl")
}
`,
			wantRan:       []bool{true},
			wantDependsOn: []string{"/root.hcl", "/data/prj.txt"},
		},
		{
			name:  "command of a configuration that is read that the path of a read file of it depends on",
			files: []string{`f:data/prj.txt:prj`},
			root: `locals {
  name = %[1]s
  data = file("${get_terragrunt_dir()}/data/${local.name}.txt")
}
`,
			config: prjSource + `
locals {
  root = read_terragrunt_config(find_in_parent_folders("root.hcl"))
}
`,
			wantRan:       []bool{true},
			wantDependsOn: []string{"/root.hcl", "/data/prj.txt"},
		},
		{
			// The read is determined, so the other command does not run.
			name:  "command of a local that the path of a read file depends on and another command",
			files: []string{`f:data/prj.txt:prj`},
			config: prjSource + `
locals {
  name  = %[1]s
  other = %[2]s
  data  = file("../data/${local.name}.txt")
}
`,
			wantRan:       []bool{true, false},
			wantDependsOn: []string{"/data/prj.txt"},
		},
		{
			// The output of the command is known once a fact needs it.
			name: "command that a fact and the path of a read file depend on",
			config: `terraform {
  source = "https://some.etc/${%[1]s}"
}

inputs = {
  doc = file("${%[1]s}.txt")
}
`,
			wantRan:       []bool{true},
			wantDependsOn: []string{"/mod/prj.txt"},
		},
		{
			name: "command of a local that a fact and the path of a read file depend on",
			config: `locals {
  name = %[1]s
}

terraform {
  source = "https://some.etc/${local.name}"
}

inputs = {
  doc = file("${local.name}.txt")
}
`,
			wantRan:       []bool{true},
			wantDependsOn: []string{"/mod/prj.txt"},
		},
		{
			// Without the output of the command, the fallback may be read.
			name: "command in an argument of try before a read",
			config: prjSource + `
inputs = {
  doc = try(%[1]s, file("fallback.txt"))
}
`,
			wantRan:       []bool{false},
			wantDependsOn: []string{"/mod/fallback.txt"},
		},
		{
			name:  "command next to a read in a for expression",
			files: []string{`f:mod/a.txt:a`},
			config: prjSource + `
inputs = {
  docs = [for name in ["a"] : { doc = file("${name}.txt"), id = %[1]s }]
}
`,
			wantRan:       []bool{false},
			wantDependsOn: []string{"/mod/a.txt"},
		},
		{
			// try stops at an argument that is not known, so the command
			// runs to determine the read, which try then does not call.
			name: "command in an argument of try before a read in a for expression",
			config: prjSource + `
inputs = {
  docs = [for name in ["a"] : try(%[1]s, file("${name}.txt"))]
}
`,
			wantRan: []bool{true},
		},
		{
			// The other command does not affect the path, so it does not
			// run.
			name:  "command next to a read in a for expression whose path needs another command",
			files: []string{`f:mod/prj.txt:prj`},
			config: prjSource + `
locals {
  docs = [for name in [""] : {
    doc    = file("${name}${%[1]s}.txt")
    unused = %[2]s
  }]
}
`,
			wantRan:       []bool{true, false},
			wantDependsOn: []string{"/mod/prj.txt"},
		},
		{
			name:  "local with a command next to a read in a for expression whose path needs another command",
			files: []string{`f:mod/prj.txt:prj`},
			config: prjSource + `
locals {
  other = %[2]s
  docs = [for name in [""] : {
    doc    = file("${name}${%[1]s}.txt")
    unused = local.other
  }]
}
`,
			wantRan:       []bool{true, false},
			wantDependsOn: []string{"/mod/prj.txt"},
		},
		{
			name:  "command next to a read in a template loop whose path needs another command",
			files: []string{`f:mod/prj.txt:prj`},
			config: prjSource + `
locals {
  docs = "%%{ for name in [""] }${file("${name}${%[1]s}.txt")}${%[2]s}%%{ endfor }"
}
`,
			wantRan:       []bool{true, false},
			wantDependsOn: []string{"/mod/prj.txt"},
		},
		{
			// The value of an element is only evaluated if its key is
			// known.
			name:  "command that the key of a for expression that reads files depends on",
			files: []string{`f:mod/prj.txt:prj`},
			config: prjSource + `
locals {
  docs = { for name in ["prj"] : "${name}-${%[1]s}" => file("${name}.txt") if %[2]s != "" }
}
`,
			wantRan:       []bool{true, true},
			wantDependsOn: []string{"/mod/prj.txt"},
		},
		{
			name:  "command in a variable of a template that the template does not use",
			files: []string{`f:mod/static.tftpl:static`},
			config: prjSource + `
inputs = {
  doc = templatefile("static.tftpl", { unused = %[1]s })
}
`,
			wantRan:       []bool{false},
			wantDependsOn: []string{"/mod/static.tftpl"},
		},
		{
			name:  "command in a variable that a template reads a file with",
			files: []string{`f:mod/name.tftpl:${file("${name}.txt")}`},
			config: prjSource + `
inputs = {
  doc = templatefile("name.tftpl", { name = %[1]s })
}
`,
			wantRan:       []bool{true},
			wantDependsOn: []string{"/mod/name.tftpl", "/mod/prj.txt"},
		},
		{
			// The variable of the for expression hides local, so the local
			// is not evaluated.
			name: "command of a local that the variable of a for expression in the source hides",
			config: `locals {
  unused = %[1]s
}

terraform {
  source = "https://some.etc/${[for local in ["prj"] : local][0]}"
}
`,
			wantRan: []bool{false},
		},
		{
			name:  "command in a variable that a template passes to try before a read",
			files: []string{`f:mod/try.tftpl:${try(name, file("fallback.txt"))}`},
			config: prjSource + `
inputs = {
  doc = templatefile("try.tftpl", { name = %[1]s })
}
`,
			wantRan:       []bool{true},
			wantDependsOn: []string{"/mod/try.tftpl"},
		},
		{
			name: "command in a for expression whose variable hides a configuration variable",
			config: prjSource + `
locals {
  unused = %[1]s
}

inputs = {
  docs = [for local in [1] : try(local.unused, file("fallback.txt"))]
}
`,
			wantRan:       []bool{false},
			wantDependsOn: []string{"/mod/fallback.txt"},
		},
		{
			// The collection of a for expression is evaluated outside of the
			// scope of its variables, even if they are named like variables of
			// the configuration.
			name: "command in the body of a for expression whose collection lists files",
			config: prjSource + `
locals {
  dir = get_terragrunt_dir()
}

inputs = {
  docs = [for local in fileset(local.dir, "*.hcl") : %[1]s]
}
`,
			wantRan: []bool{false},
		},
		{
			name: "command with the options of Terragrunt",
			config: `terraform {
  source = "https://some.etc/${%[1]s}"
}

dependencies {
  paths = ["../${%[2]s}", "../${%[3]s}"]
}
`,
			wantRan: []bool{true, true, true},
		},
		{
			name: "commands of an exposed include that the source does not depend on",
			root: `locals {
  module = "prj"
  unused = %[1]s
}

inputs = {
  id = %[2]s
}
`,
			config: includeRoot + `
terraform {
  source = "https://some.etc/${include.root.locals.module}"
}
`,
			wantRan: []bool{false, false},
		},
		{
			name: "command of an exposed include that the source depends on",
			root: `locals {
  unused = %[1]s
}

inputs = {
  module = %[2]s
  id     = %[3]s
}
`,
			config: includeRoot + `
terraform {
  source = "https://some.etc/${include.root.inputs.module}"
}
`,
			wantRan: []bool{false, true, true},
		},
		{
			// The reads of the parts that are not evaluated are found by
			// the sweep.
			name: "commands of the autoinclude of an exposed include that the source does not depend on",
			root: `locals {
  module = "prj"
}
`,
			files: []string{
				`f:terragrunt.autoinclude.hcl:locals {
  unused = try(%[1]s, file("fallback.txt"))
}

inputs = {
  id  = %[2]s
  doc = file("data.txt")
}
`,
			},
			config: includeRoot + `
terraform {
  source = "https://some.etc/${include.root.locals.module}"
}
`,
			wantRan:       []bool{false, false},
			wantDependsOn: []string{"/terragrunt.autoinclude.hcl", "/fallback.txt", "/data.txt"},
		},
		{
			name: "commands that the autoinclude of an exposed include inherits and that the source does not depend on",
			root: `locals {
  module = "prj"
}
`,
			files: []string{
				`f:terragrunt.autoinclude.hcl:include {
  path = find_in_parent_folders("common.hcl")
}
`,
				`f:common.hcl:inputs = {
  id = %[1]s
}

generate "provider" {
  path      = "provider.tf"
  if_exists = "overwrite"
  contents  = %[2]s
}
`,
			},
			config: includeRoot + `
terraform {
  source = "https://some.etc/${include.root.locals.module}"
}
`,
			wantRan:       []bool{false, false},
			wantDependsOn: []string{"/terragrunt.autoinclude.hcl", "/common.hcl"},
		},
		{
			name: "command that the autoinclude of an exposed include inherits and that the source depends on",
			root: `inputs = {
  module = "prj"
}
`,
			files: []string{
				`f:terragrunt.autoinclude.hcl:include {
  path = find_in_parent_folders("common.hcl")
}

locals {
  unused = %[1]s
}

generate "provider" {
  path      = "provider.tf"
  if_exists = "overwrite"
  contents  = %[2]s
}
`,
				`f:common.hcl:inputs = {
  module = %[3]s
}
`,
			},
			config: includeRoot + `
terraform {
  source = "https://some.etc/${include.root.inputs.module}"
}
`,
			wantRan: []bool{false, false, true},
		},
		{
			// The files that the read configuration reads are tracked without
			// its values.
			name: "commands of a configuration that is read and that no fact depends on",
			root: `locals {
  unused = %[1]s
}

inputs = {
  id = %[2]s
}
`,
			config: `terraform {
  source = "https://some.etc/prj"
}

inputs = {
  common = read_terragrunt_config(find_in_parent_folders("root.hcl"))
}
`,
			wantRan: []bool{false, false},
		},
		{
			name: "command in an argument of try before a read in a configuration that is read and that no fact depends on",
			root: `locals {
  doc = try(%[1]s, file("${get_terragrunt_dir()}/fallback.txt"))
}
`,
			config: prjSource + `
inputs = {
  common = read_terragrunt_config(find_in_parent_folders("root.hcl"))
}
`,
			wantRan:       []bool{false},
			wantDependsOn: []string{"/root.hcl", "/fallback.txt"},
		},
		{
			// The included file is read, so the command runs.
			name: "command in the include of a configuration that is read and that no fact depends on",
			files: []string{
				`f:other/unit.hcl:include {
  path = "${%[1]s}.hcl"
}
`,
				`f:other/prj.hcl:locals {
  doc = file("data.txt")
}
`,
			},
			config: prjSource + `
inputs = {
  other = read_terragrunt_config("../other/unit.hcl")
}
`,
			wantRan:       []bool{true},
			wantDependsOn: []string{"/other/unit.hcl", "/other/prj.hcl", "/other/data.txt"},
		},
		{
			// A configuration that is read is evaluated as a whole.
			name: "commands of a configuration that is read and that the source depends on",
			root: `locals {
  module = %[1]s
}

inputs = {
  id = %[2]s
}
`,
			config: `locals {
  common = read_terragrunt_config(find_in_parent_folders("root.hcl"))
}

terraform {
  source = "https://some.etc/${local.common.locals.module}"
}
`,
			wantRan: []bool{true, true},
		},
		{
			// Terragrunt keeps no output of a command without cache, so
			// the same command with cache runs again, and its output may
			// differ.
			name: "command with cache that the path of a read file depends on and that a fact ran without cache",
			config: `terraform {
  source = "https://some.etc/${%[3]s}"
}

inputs = {
  doc = file("${%[4]s}.txt")
}
`,
			wantRan:       []bool{false, false, true},
			wantDependsOn: []string{"/mod/prj.txt"},
		},
		{
			name: "command with cache that the path of a read file depends on and that a fact ran with and without cache",
			config: `terraform {
  source = "https://some.etc/${%[4]s}${trimprefix(%[3]s, "prj")}"
}

inputs = {
  doc = file("${%[4]s}.txt")
}
`,
			wantRan:       []bool{false, false, true},
			wantDependsOn: []string{"/mod/prj.txt"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.New(t)

			exe, err := os.Executable()
			assert.NoError(t, err)

			options := []string{`"--terragrunt-quiet", `, `"--terragrunt-global-cache", `, `"--terragrunt-no-cache", `}
			var (
				markers []string
				calls   []any
			)
			for i := range 3 {
				marker := filepath.Join(s.RootDir(), fmt.Sprintf("spy%d.ran", i))
				markers = append(markers, marker)
				calls = append(calls, fmt.Sprintf(`run_cmd(%s%q, %q, %q, "prj")`,
					options[i], filepath.ToSlash(exe), spyCommand, filepath.ToSlash(marker)))
			}
			// The fourth call is the command of the third, with cache.
			calls = append(calls, fmt.Sprintf(`run_cmd(%q, %q, %q, "prj")`,
				filepath.ToSlash(exe), spyCommand, filepath.ToSlash(markers[2])))
			// A configuration without a command has no verbs to format.
			withCalls := func(config string) string {
				if !strings.Contains(config, "%[") {
					return config
				}
				return fmt.Sprintf(config, calls...)
			}
			layout := []string{`f:mod/terragrunt.hcl:` + withCalls(tc.config)}
			if tc.root != "" {
				layout = append(layout, `f:root.hcl:`+withCalls(tc.root))
			}
			for _, file := range tc.files {
				layout = append(layout, withCalls(file))
			}
			s.BuildTree(layout)

			modules, err := tg.ScanModules(s.RootDir(), project.NewPath("/"), true)
			assert.NoError(t, err)
			assert.EqualInts(t, 1, len(modules))
			assert.EqualStrings(t, "https://some.etc/prj", modules[0].Source)

			for i, want := range tc.wantRan {
				_, err := os.Stat(markers[i])
				assert.IsTrue(t, (err == nil) == want, "command %d ran: %t, want %t", i, err == nil, want)
			}
			mod := modules[0]
			for _, file := range tc.wantDependsOn {
				assert.IsTrue(t, slices.Contains(mod.DependsOn, project.NewPath(file)),
					"the module does not depend on %s, only on %v", file, mod.DependsOn)
			}
			assert.EqualInts(t, tc.wantUndetermined, len(mod.UndeterminedReads),
				"undetermined reads: %+v", mod.UndeterminedReads)
			for _, read := range mod.UndeterminedReads {
				assert.IsTrue(t, strings.Contains(read.Reason, tc.wantReason),
					"the reason %q does not tell %q", read.Reason, tc.wantReason)
			}
		})
	}
}

// A cycle is an error of a scan, which orders the modules. A module that is
// loaded on its own is not compared with the others, so that the commands
// that do not order Terragrunt modules work in a project with a cycle.
func TestLoadModuleDoesNotCheckForDependencyCycles(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		`f:a/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"
}

dependency "b" {
  config_path = "../b"
}
`,
		`f:b/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"
}

dependency "a" {
  config_path = "../a"
}
`,
	})

	for _, dir := range []string{"/a", "/b"} {
		mod, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath(dir), "terragrunt.hcl", false)
		assert.NoError(t, err)
		assert.IsTrue(t, isModule, "%s is a module", dir)
		assert.EqualInts(t, 1, len(mod.DependencyBlocks), "dependency blocks of %s", dir)
	}

	_, err := tg.ScanModules(s.RootDir(), project.NewPath("/"), false)
	assert.IsTrue(t, errors.IsKind(err, tg.ErrDependencyCycle), "want a dependency cycle error, got: %v", err)
}

func TestExtractorLoadsModulesFromSeveralGoroutines(t *testing.T) {
	t.Parallel()

	const numModules = 20

	s := sandbox.New(t)
	exe, err := os.Executable()
	assert.NoError(t, err)
	marker := filepath.Join(s.RootDir(), "spy.ran")

	layout := []string{
		`f:common.hcl:locals {
  name = "prj"
}
`,
		fmt.Sprintf(`f:root.hcl:locals {
  common = read_terragrunt_config(find_in_parent_folders("common.hcl"))
  name   = run_cmd("--terragrunt-global-cache", %q, %q, %q, "prj")
}

terraform {
  source = "https://some.etc/${local.common.locals.name}/${local.name}"
}
`, filepath.ToSlash(exe), spyCommand, filepath.ToSlash(marker)),
	}
	for i := range numModules {
		layout = append(layout, fmt.Sprintf(`f:mod%d/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}
`, i))
	}
	s.BuildTree(layout)

	type result struct {
		mod *tg.Module
		err error
	}
	results := make(chan result, numModules)
	for i := range numModules {
		go func() {
			dir := project.NewPath(fmt.Sprintf("/mod%d", i))
			mod, _, err := tg.LoadModule(s.RootDir(), dir, "terragrunt.hcl", true)
			results <- result{mod: mod, err: err}
		}()
	}
	for range numModules {
		res := <-results
		assert.NoError(t, res.err)
		assert.EqualStrings(t, "https://some.etc/prj/prj", res.mod.Source)
		assert.EqualInts(t, 2, len(res.mod.DependsOn))
	}
}

// This test swaps os.Stdout and os.Stderr, so it must not run in parallel.
func TestExtractorKeepsCommandOutputOffStdoutAndStderr(t *testing.T) {
	const sentinel = "tg-output-sentinel"

	s := sandbox.New(t)
	exe, err := os.Executable()
	assert.NoError(t, err)
	marker := filepath.Join(s.RootDir(), "spy.ran")
	s.BuildTree([]string{
		fmt.Sprintf(`f:mod/terragrunt.hcl:terraform {
  source = "https://some.etc/${run_cmd(%q, %q, %q, %q)}"
}
`, filepath.ToSlash(exe), spyCommand, filepath.ToSlash(marker), sentinel),
	})

	var modules tg.Modules
	stdout, stderr := captureOutput(t, func() {
		modules, err = tg.ScanModules(s.RootDir(), project.NewPath("/"), true)
	})
	assert.NoError(t, err)
	assert.EqualInts(t, 1, len(modules))
	assert.EqualStrings(t, "https://some.etc/"+sentinel, modules[0].Source)

	assert.IsTrue(t, !strings.Contains(stdout, sentinel), "command output leaked to stdout: %q", stdout)
	assert.IsTrue(t, !strings.Contains(stderr, sentinel), "command output leaked to stderr: %q", stderr)
}

// This test swaps printer.Stderr, so it must not run in parallel.
func TestExtractorWarnsAboutFilesOutsideTheProject(t *testing.T) {
	type testcase struct {
		name string
		// layout of the sandbox. The project is its "project" directory, so
		// everything else is outside the project.
		layout []string
	}

	for _, tc := range []testcase{
		{
			name: "file read outside the project",
			layout: []string{
				`f:outside.txt:content`,
				`f:project/mod/terragrunt.hcl:` + prjSource + `
locals {
  out = file("../../outside.txt")
}
`,
			},
		},
		{
			name: "var file outside the project",
			layout: []string{
				`f:common.tfvars:hello = "world"`,
				`f:project/mod/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "common_vars" {
    commands           = ["plan"]
    required_var_files = [find_in_parent_folders("common.tfvars")]
  }
}
`,
			},
		},
		{
			name: "include outside the project",
			layout: []string{
				`f:root.hcl:`,
				`f:project/mod/terragrunt.hcl:` + prjSource + `
include "root" {
  path = "../../root.hcl"
}
`,
			},
		},
		{
			name: "include found in a parent folder outside the project",
			layout: []string{
				`f:root.hcl:`,
				`f:project/mod/terragrunt.hcl:` + prjSource + `
include "root" {
  path = find_in_parent_folders("root.hcl")
}
`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sandbox.NoGit(t, false)
			s.BuildTree(tc.layout)

			var warnings bytes.Buffer
			origStderr := printer.Stderr
			printer.Stderr = printer.NewPrinter(&warnings)
			defer func() { printer.Stderr = origStderr }()

			rootdir := filepath.Join(s.RootDir(), "project")
			modules, err := tg.ScanModules(rootdir, project.NewPath("/"), true)
			assert.NoError(t, err)
			assert.EqualInts(t, 1, len(modules))
			assert.EqualInts(t, 0, len(modules[0].DependsOn))

			const want = "Terramate change detection cannot track files outside the project. Ignoring"
			assert.IsTrue(t, strings.Contains(warnings.String(), want),
				"want a warning containing %q, got %q", want, warnings.String())
		})
	}
}

// This test swaps printer.Stderr, so it must not run in parallel.
func TestExtractorWarnsAboutNullConfigPaths(t *testing.T) {
	type testcase struct {
		name   string
		config string
		// want is the warning, if one is expected.
		want string
	}

	for _, tc := range []testcase{
		{
			name: "config_path that is null",
			config: prjSource + `
dependency "b" {
  config_path = null
}
`,
			want: `/a/terragrunt.hcl:6: dependency "b" sets config_path to null; Terramate takes it as disabled, ` +
				`but Terragrunt 1.2.4 and later reject this. Set enabled = false to keep it working with every version.`,
		},
		{
			name: "config_path that is null in a block that disables itself",
			config: prjSource + `
dependency "b" {
  config_path = null
  enabled     = false
}
`,
		},
		{
			name: "config_path that is not known",
			config: prjSource + `
dependency "b" {
  config_path = "../${get_working_dir()}"
}
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sandbox.NoGit(t, false)
			s.BuildTree([]string{`f:a/terragrunt.hcl:` + tc.config})

			var warnings bytes.Buffer
			origStderr := printer.Stderr
			printer.Stderr = printer.NewPrinter(&warnings)
			defer func() { printer.Stderr = origStderr }()

			// The warning is printed once, however often the module is
			// loaded.
			var mod *tg.Module
			for range 2 {
				var err error
				mod, _, err = tg.LoadModule(s.RootDir(), project.NewPath("/a"), "terragrunt.hcl", false)
				assert.NoError(t, err)
			}
			if tc.want == "" {
				assert.EqualInts(t, 0, len(mod.Warnings), "warnings: %v", mod.Warnings)
				assert.EqualStrings(t, "", warnings.String())
				return
			}
			assert.EqualInts(t, 1, len(mod.Warnings), "warnings: %v", mod.Warnings)
			assert.EqualInts(t, 1, strings.Count(warnings.String(), tc.want),
				"want the warning %q once, got %q", tc.want, warnings.String())
		})
	}
}

// captureOutput returns what fn writes to os.Stdout and os.Stderr.
func captureOutput(t *testing.T, fn func()) (stdout, stderr string) {
	t.Helper()

	outR, outW, pipeErr := os.Pipe()
	assert.NoError(t, pipeErr)
	errR, errW, pipeErr := os.Pipe()
	assert.NoError(t, pipeErr)

	origStdout, origStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	defer func() {
		os.Stdout, os.Stderr = origStdout, origStderr
	}()

	outCh, errCh := make(chan string), make(chan string)
	go func() { data, _ := io.ReadAll(outR); outCh <- string(data) }()
	go func() { data, _ := io.ReadAll(errR); errCh <- string(data) }()

	fn()

	assert.NoError(t, outW.Close())
	assert.NoError(t, errW.Close())
	return <-outCh, <-errCh
}

func TestExtractorMakesAnAbsoluteSourceRelativeThroughSymlinks(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("creating symbolic links needs privileges on Windows")
	}

	for _, tc := range []struct {
		name   string
		source string
		want   string
	}{
		{name: "source that exists", source: "link/app", want: "../shared/modules/app"},
		// A source that does not exist stays absolute, as the embedded
		// Terragrunt library left it.
		{name: "source that does not exist", source: "link/other"},
		{name: "source below a link that does not exist", source: "link/other/app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				`f:shared/modules/app/main.tf:# empty file`,
				`f:abc/terragrunt.hcl:terraform {
  source = "${get_terragrunt_dir()}/` + tc.source + `"
}
`,
				`l:shared/modules:abc/link`,
			})
			mod, isModule, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/abc"), "terragrunt.hcl", false, tg.Env{})
			assert.NoError(t, err)
			assert.IsTrue(t, isModule, "not a module")
			want := tc.want
			if want == "" {
				want = filepath.ToSlash(filepath.Join(s.RootDir(), "abc", tc.source))
			}
			assert.EqualStrings(t, want, mod.Source)
		})
	}
}

// An absolute local source that does not exist stays absolute, as the
// embedded Terragrunt library left it: change detection does not take it for
// a local source.
func TestExtractorKeepsAnAbsoluteSourceThatDoesNotExist(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		layout []string
		source string
	}{
		{name: "source below the module", source: "modules/app"},
		{name: "source in another directory", source: "../modules/app"},
		{name: "source below a file", layout: []string{`f:abc/modules:not a directory`}, source: "modules/app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.NoGit(t, true)
			s.BuildTree(append([]string{`f:abc/terragrunt.hcl:terraform {
  source = "${get_terragrunt_dir()}/` + tc.source + `"
}
`}, tc.layout...))
			mod, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath("/abc"), "terragrunt.hcl", false)
			assert.NoError(t, err)
			assert.IsTrue(t, isModule, "not a module")
			want := filepath.ToSlash(filepath.Join(s.RootDir(), "abc")) + "/" + tc.source
			assert.EqualStrings(t, want, mod.Source)
		})
	}
}

// Terragrunt before 1.1.0 ignores the autoinclude file, so a unit whose
// autoinclude file is not valid works with these versions, and is loaded.
// Any change changes it, since later versions fail on it.
func TestExtractorLoadsAModuleWhoseAutoincludeFileIsNotValid(t *testing.T) {
	t.Parallel()
	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		`f:app/terragrunt.hcl:` + prjSource,
		`f:app/terragrunt.autoinclude.hcl:locals {
  x =
`,
	})
	mod, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", true)
	assert.NoError(t, err)
	assert.IsTrue(t, isModule)
	assert.EqualStrings(t, "https://some.etc/prj", mod.Source)
	assert.EqualInts(t, 1, len(mod.UndeterminedReads), "undetermined reads: %v", mod.UndeterminedReads)
	reason := mod.UndeterminedReads[0].Reason
	assert.IsTrue(t, strings.HasPrefix(reason, reasonAutoincludeDisagree+"; Terragrunt 1.1.0 and later fail: "),
		"unexpected reason: %s", reason)
}

func TestExtractorLoadsADeepMergedNullDependencyThatAnAutoincludeReplaces(t *testing.T) {
	t.Parallel()
	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		`f:root.hcl:dependency "db" {
  config_path = "../db"
}
`,
		`f:app/terragrunt.hcl:` + prjSource + `
include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

dependency "db" {
  config_path = null
}
`,
		`f:app/terragrunt.autoinclude.hcl:dependency "db" {
  config_path = "../db"
}
`,
		`f:db/terragrunt.hcl:` + prjSource,
	})
	mod, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", true)
	assert.NoError(t, err)
	assert.IsTrue(t, isModule)
	assert.EqualStrings(t, "[/db]", fmt.Sprint(mod.DependencyBlocks.Strings()))
	assert.EqualInts(t, 1, len(mod.UndeterminedReads), "undetermined reads: %v", mod.UndeterminedReads)
	reason := mod.UndeterminedReads[0].Reason
	assert.IsTrue(t, strings.HasPrefix(reason, reasonAutoincludeDisagree+"; Terragrunt before 1.1.0 fails: "),
		"unexpected reason: %s", reason)
}

// Terragrunt 1.1.0 and later merge the autoinclude file, which moves the
// dependency to a known directory. Older versions ignore it, and their
// dependency block cannot be determined. The module tells that its
// dependency blocks are incomplete for these versions. The block orders
// nothing, and any change changes the module, so a load that tracks the
// dependencies does not fail on it.
func TestExtractorKeepsTheUnresolvedDependenciesOfOtherVersions(t *testing.T) {
	t.Parallel()
	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		`f:new/terragrunt.hcl:` + prjSource,
		`f:app/terragrunt.hcl:` + prjSource + `
dependency "x" {
  config_path = "../${get_working_dir()}"
}
`,
		`f:app/terragrunt.autoinclude.hcl:dependency "x" {
  config_path = "../new"
}
`,
	})
	for _, trackDependencies := range []bool{false, true} {
		mod, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl",
			trackDependencies)
		assert.NoError(t, err, "trackDependencies %t", trackDependencies)
		assert.IsTrue(t, isModule)
		assert.EqualStrings(t, "[/new]", fmt.Sprint(mod.DependencyBlocks.Strings()))
		assert.EqualStrings(t, "[/new]", fmt.Sprint(mod.After.Strings()))
		assert.EqualInts(t, 1, len(mod.UnresolvedDependencies), "unresolved dependencies: %v", mod.UnresolvedDependencies)
		dep := mod.UnresolvedDependencies[0]
		assert.IsTrue(t, dep.DependencyBlock, "the unresolved dependency is a dependency block")
		assert.EqualStrings(t, "cannot determine dependency.x.config_path: the working directory of Terragrunt is only known when Terragrunt runs",
			dep.Reason)
		assert.IsTrue(t, slices.ContainsFunc(mod.UndeterminedReads, func(read tg.UndeterminedRead) bool {
			return read.Reason == dep.Reason
		}), "any change changes the module: %v", mod.UndeterminedReads)
	}
}

// read_terragrunt_config fails on a configuration whose includes or
// autoinclude fail to load, or that has a feature flag without default, and
// try catches it. Terragrunt reads the files that it loads before it fails,
// and a change to them can make the read succeed, which changes the value
// of the try. So the module depends on them.
func TestExtractorTracksTheFilesOfAConfigurationReadThatFails(t *testing.T) {
	t.Parallel()

	const (
		reader = `f:app/terragrunt.hcl:locals {
  name = try(read_terragrunt_config("../shared/cfg.hcl").locals.name, "fallback")
}

terraform {
  source = "https://some.etc/${local.name}"
}
`
		base = `f:shared/base.hcl:locals {
  base = "b"
}
`
		cfgLocals = `
locals {
  name = "new"
}
`
		includeBase = `include "base" {
  path = "base.hcl"
}
`
		includeOther = `
include "other" {
  path = "other.hcl"
}
`
	)

	type testcase struct {
		name          string
		layout        []string
		wantDependsOn []string
	}

	for _, tc := range []testcase{
		{
			name: "included file with a feature flag without default",
			layout: []string{
				`f:shared/cfg.hcl:` + includeBase + cfgLocals,
				`f:shared/base.hcl:feature "x" {}
`,
			},
			wantDependsOn: []string{"/shared/cfg.hcl", "/shared/base.hcl"},
		},
		{
			name: "included file that is not valid",
			layout: []string{
				`f:shared/cfg.hcl:` + includeBase + includeOther + cfgLocals,
				base,
				`f:shared/other.hcl:locals {
`,
			},
			wantDependsOn: []string{"/shared/cfg.hcl", "/shared/base.hcl", "/shared/other.hcl"},
		},
		{
			name: "included file that does not exist",
			layout: []string{
				`f:shared/cfg.hcl:` + includeBase + includeOther + cfgLocals,
				base,
			},
			wantDependsOn: []string{"/shared/cfg.hcl", "/shared/base.hcl", "/shared/other.hcl"},
		},
		{
			name: "included file that includes a file",
			layout: []string{
				`f:shared/cfg.hcl:` + includeBase + includeOther + cfgLocals,
				base,
				`f:shared/other.hcl:` + includeBase,
			},
			wantDependsOn: []string{"/shared/cfg.hcl", "/shared/base.hcl", "/shared/other.hcl"},
		},
		{
			name: "autoinclude file that is not valid",
			layout: []string{
				`f:shared/cfg.hcl:` + cfgLocals,
				`f:shared/terragrunt.autoinclude.hcl:locals {
`,
			},
			wantDependsOn: []string{"/shared/cfg.hcl", "/shared/terragrunt.autoinclude.hcl"},
		},
		{
			name: "autoinclude file whose included file does not exist",
			layout: []string{
				`f:shared/cfg.hcl:` + cfgLocals,
				`f:shared/terragrunt.autoinclude.hcl:` + includeBase + includeOther,
				base,
			},
			wantDependsOn: []string{
				"/shared/cfg.hcl", "/shared/terragrunt.autoinclude.hcl",
				"/shared/base.hcl", "/shared/other.hcl",
			},
		},
		{
			name: "autoinclude file of an included file that is not valid",
			layout: []string{
				`f:shared/cfg.hcl:include "base" {
  path = "../inc/base.hcl"
}
` + cfgLocals,
				`f:inc/base.hcl:locals {
  base = "b"
}
`,
				`f:inc/terragrunt.autoinclude.hcl:locals {
`,
			},
			wantDependsOn: []string{"/shared/cfg.hcl", "/inc/base.hcl", "/inc/terragrunt.autoinclude.hcl"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			s.BuildTree(append([]string{reader}, tc.layout...))
			mod, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", true)
			assert.NoError(t, err)
			assert.IsTrue(t, isModule)
			for _, file := range tc.wantDependsOn {
				assert.IsTrue(t, slices.Contains(mod.DependsOn, project.NewPath(file)),
					"the module does not depend on %s, only on %v", file, mod.DependsOn)
			}
		})
	}
}

// Terragrunt 1.2.4 reads a configuration again after a command creates or
// replaces it. Older versions evaluate the configuration more than once,
// and their first read already finds what the command wrote.
func TestExtractorReadsAConfigurationThatACommandWrites(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	assert.NoError(t, err)

	type testcase struct {
		name       string
		existing   bool
		read       string
		wantSource string
	}

	for _, tc := range []testcase{
		{
			name:       "configuration that a command creates",
			read:       `can(read_terragrunt_config("cfg.hcl"))`,
			wantSource: "https://some.etc/prj-false-true",
		},
		{
			name:       "configuration that a command replaces",
			existing:   true,
			read:       `try(read_terragrunt_config("cfg.hcl").locals.name, "none")`,
			wantSource: "https://some.etc/prj-old-none",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.NoGit(t, true)
			// The spy writes an empty configuration. It runs after the
			// first read, whose value it prints, and before the second.
			cfg := filepath.Join(s.RootDir(), "app", "cfg.hcl")
			layout := []string{
				`f:app/terragrunt.hcl:locals {
  before = ` + tc.read + `
  create = run_cmd(` + fmt.Sprintf("%q, %q, %q", filepath.ToSlash(exe), spyCommand, filepath.ToSlash(cfg)) + `, "prj-${local.before}")
  after  = "${local.create}-${` + tc.read + `}"
}

terraform {
  source = "https://some.etc/${local.after}"
}
`,
			}
			if tc.existing {
				layout = append(layout, `f:app/cfg.hcl:locals {
  name = "old"
}
`)
			}
			s.BuildTree(layout)
			mod, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", true)
			assert.NoError(t, err)
			assert.IsTrue(t, isModule)
			assert.EqualStrings(t, tc.wantSource, mod.Source)
			assert.IsTrue(t, slices.Contains(mod.DependsOn, project.NewPath("/app/cfg.hcl")),
				"the module does not depend on /app/cfg.hcl, only on %v", mod.DependsOn)
		})
	}
}

// The sweep runs a command without cache that the path of a read needs, as
// Terragrunt runs it, and evaluates the for expression of the read again to
// tell if it skipped the read. That evaluation must not run the command
// again: Terragrunt runs it for each evaluation of the configuration, and
// the extractor evaluates the expression once.
func TestExtractorRunsACommandWithoutCacheOnceForASweptLoop(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	assert.NoError(t, err)
	s := sandbox.NoGit(t, true)
	counter := filepath.Join(s.RootDir(), "counter")
	s.BuildTree([]string{
		`f:app/terragrunt.hcl:` + prjSource + `
locals {
  files = [for f in split(",", run_cmd("--terragrunt-no-cache", ` +
			fmt.Sprintf("%q, %q, %q", filepath.ToSlash(exe), countSpyCommand, filepath.ToSlash(counter)) +
			`, "a.txt,b.txt")) : file(f) if get_working_dir() != ""]
}
`,
		`f:app/a.txt:a`,
		`f:app/b.txt:b`,
	})
	mod, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", true)
	assert.NoError(t, err)
	assert.IsTrue(t, isModule)
	// The condition is not known, so the read is not determined.
	assert.EqualInts(t, 1, len(mod.UndeterminedReads), "undetermined reads: %+v", mod.UndeterminedReads)

	runs, err := os.ReadFile(counter)
	assert.NoError(t, err)
	assert.EqualInts(t, 1, strings.Count(string(runs), "ran"), "the runs of the command")
}

// A configuration that reads itself through a command that rewrites it is
// a cycle: Terragrunt 1.2.4 fails on it, so that try catches it, and
// Terragrunt 0.91.3 and 1.0.0 do not stop. Each sweep of the configuration
// runs the command, which leaves another version of the file to sweep, so
// the sweep reads a file version that changes again at most once more, and
// the further reads are not determined.
func TestExtractorStopsSweepingAConfigurationThatACommandKeepsChanging(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	assert.NoError(t, err)
	s := sandbox.NoGit(t, true)
	cfg := filepath.Join(s.RootDir(), "app", "cfg.hcl")
	s.BuildTree([]string{
		`f:app/terragrunt.hcl:locals {
  cfg = try(read_terragrunt_config("cfg.hcl"), "none")
}

terraform {
  source = "https://some.etc/${try(local.cfg.locals.name, local.cfg)}"
}
`,
		`f:app/cfg.hcl:locals {
  c = read_terragrunt_config(run_cmd("--terragrunt-no-cache", ` +
			fmt.Sprintf("%q, %q, %q", filepath.ToSlash(exe), rewriteSpyCommand, filepath.ToSlash(cfg)) + `))
}
`,
	})

	type result struct {
		mod      *tg.Module
		isModule bool
		err      error
	}
	done := make(chan result, 1)
	go func() {
		mod, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", true)
		done <- result{mod, isModule, err}
	}()
	var res result
	finished := false
	select {
	case res = <-done:
		finished = true
	case <-time.After(time.Minute):
	}
	assert.IsTrue(t, finished, "loading the module does not finish")
	assert.NoError(t, res.err)
	assert.IsTrue(t, res.isModule)
	assert.EqualStrings(t, "https://some.etc/none", res.mod.Source)
	assert.IsTrue(t, slices.Contains(res.mod.DependsOn, project.NewPath("/app/cfg.hcl")),
		"the module does not depend on /app/cfg.hcl, only on %v", res.mod.DependsOn)
	assert.EqualInts(t, 1, len(res.mod.UndeterminedReads), "undetermined reads: %+v", res.mod.UndeterminedReads)

	content, err := os.ReadFile(cfg)
	assert.NoError(t, err)
	// The command runs a few times, not once for each version that it
	// writes.
	runs := strings.Count(string(content), "# rewritten")
	assert.IsTrue(t, runs <= 5, "the command ran %d times", runs)
}

// Terragrunt 0.91.3 and earlier evaluate the variable feature of an included
// file with the feature flags of the unit over its own, later versions with
// its own. The module depends on the var files of both.
func TestExtractorTracksTheFeatureFlagsOfTheUnitInAnIncludedFile(t *testing.T) {
	t.Parallel()

	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		`f:x-a.tfvars:`,
		`f:x-b.tfvars:`,
		`f:root.hcl:feature "x" {
  default = "a"
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../x-${feature.x.value}.tfvars"]
  }
}
`,
		`f:app/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

feature "x" {
  default = "b"
}
`,
	})
	mod, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", true)
	assert.NoError(t, err)
	assert.IsTrue(t, isModule)
	assert.EqualStrings(t, "https://some.etc/prj", mod.Source)
	for _, file := range []string{"/x-a.tfvars", "/x-b.tfvars"} {
		assert.IsTrue(t, slices.Contains(mod.DependsOn, project.NewPath(file)),
			"the module does not depend on %s, only on %v", file, mod.DependsOn)
	}
	assert.EqualInts(t, 0, len(mod.UndeterminedReads), "undetermined reads: %+v", mod.UndeterminedReads)
}

// The feature flags of the unit that Terragrunt 0.91.3 and earlier take for
// a file that it includes or reads are also the ones of the files that the
// unit merges, which they take from a first parse of the unit, so a file
// that an include block reads has the flags of a later include too. The
// module depends on the var files of all versions.
func TestExtractorTracksTheFeatureFlagsThatTheUnitMerges(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		`f:x-b.tfvars:`,
		`f:x-u.tfvars:`,
		`f:flags.hcl:feature "x" {
  default = "u"
}
`,
		`f:other.hcl:feature "x" {
  default = "b"
}

locals {
  x = feature.x.value
}
`,
		`f:path.hcl:feature "x" {
  default = "b"
}

locals {
  path = "${get_repo_root()}/root-${feature.x.value}.hcl"
}
`,
		`f:root-b.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../x-b.tfvars"]
  }
}
`,
		`f:root-u.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../x-u.tfvars"]
  }
}
`,
		`f:read/terragrunt.hcl:include "flags" {
  path = find_in_parent_folders("flags.hcl")
}

locals {
  other = read_terragrunt_config(find_in_parent_folders("other.hcl"))
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../x-${local.other.locals.x}.tfvars"]
  }
}
`,
		`f:include-path/terragrunt.hcl:include "root" {
  path = read_terragrunt_config(find_in_parent_folders("path.hcl")).locals.path
}

include "flags" {
  path = find_in_parent_folders("flags.hcl")
}
`,
	})
	for _, dir := range []string{"/read", "/include-path"} {
		mod, isModule, err := tg.LoadModule(s.RootDir(), project.NewPath(dir), "terragrunt.hcl", true)
		assert.NoError(t, err)
		assert.IsTrue(t, isModule)
		assert.EqualStrings(t, "https://some.etc/prj", mod.Source)
		for _, file := range []string{"/x-b.tfvars", "/x-u.tfvars"} {
			assert.IsTrue(t, slices.Contains(mod.DependsOn, project.NewPath(file)),
				"%s: the module does not depend on %s, only on %v", dir, file, mod.DependsOn)
		}
		assert.EqualInts(t, 0, len(mod.UndeterminedReads), "%s: undetermined reads: %+v", dir, mod.UndeterminedReads)
	}
}

// Terragrunt 0.82.0 first parses the unit with the feature flags of
// TG_FEATURE and of the command line merged, Terragrunt 0.88.0 to 0.91.3
// with the ones of the command line only. A file that an include block reads
// selects another include in each, and the unit has the feature flags of that
// include for the files that it reads. The module depends on the var files
// of all versions.
func TestExtractorTracksTheFeatureFlagsThatTheUnitMergesWithTheEnvironment(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		`f:x-b.tfvars:`,
		`f:x-c.tfvars:`,
		`f:x-o.tfvars:`,
		`f:path.hcl:feature "x" {
  default = "b"
}

locals {
  path = "${get_repo_root()}/root-${feature.x.value}.hcl"
}
`,
		`f:root-b.hcl:feature "y" {
  default = "b"
}
`,
		`f:root-c.hcl:feature "y" {
  default = "c"
}
`,
		`f:other.hcl:feature "y" {
  default = "o"
}

locals {
  y = feature.y.value
}
`,
		`f:app/terragrunt.hcl:include "root" {
  path = read_terragrunt_config(find_in_parent_folders("path.hcl")).locals.path
}

locals {
  other = read_terragrunt_config(find_in_parent_folders("other.hcl"))
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../x-${local.other.locals.y}.tfvars"]
  }
}
`,
	})
	env := tg.Env{
		Vars:     map[string]string{"TG_FEATURE": "x=c"},
		Features: []string{"z=1"},
	}
	mod, isModule, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/app"), "terragrunt.hcl", false, env)
	assert.NoError(t, err)
	assert.IsTrue(t, isModule)
	for _, file := range []string{"/x-b.tfvars", "/x-c.tfvars", "/x-o.tfvars", "/root-b.hcl", "/root-c.hcl"} {
		assert.IsTrue(t, slices.Contains(mod.DependsOn, project.NewPath(file)),
			"the module does not depend on %s, only on %v", file, mod.DependsOn)
	}
	assert.EqualInts(t, 0, len(mod.UndeterminedReads), "undetermined reads: %+v", mod.UndeterminedReads)
}
