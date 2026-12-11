// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package core_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/madlambda/spells/assert"
	. "github.com/terramate-io/terramate/e2etests/internal/runner"
	"github.com/terramate-io/terramate/test"
	. "github.com/terramate-io/terramate/test/hclwrite/hclutils"
	"github.com/terramate-io/terramate/test/sandbox"
)

func TestListChangedTerragruntStacks(t *testing.T) {
	t.Parallel()

	// undeterminedRead reads a file whose path Terramate cannot determine,
	// and a file whose path it can.
	const undeterminedRead = `terraform {
  source = "github.com/some/repo"
}

locals {
  shared = file("../shared.txt")
}

inputs = {
  doc = file("${get_working_dir()}.txt")
}
`

	type testcase struct {
		name   string
		layout []string

		// change is the file that changes after the stacks of the Terragrunt
		// modules were created and committed.
		change string

		// remove tells if the change deletes the file.
		remove bool

		want RunExpected
	}

	for _, tc := range []testcase{
		{
			// Terragrunt removed the inputs of a dependency in 1.0. Terramate
			// reads the configurations of the versions before it, too.
			name: "module that uses the inputs of a dependency",
			layout: []string{
				`f:shared.txt:content`,
				`f:a/terragrunt.hcl:` + Doc(
					Block("terraform",
						Str("source", "github.com/some/repo"),
					),
					Block("locals",
						Expr("shared", `file("../shared.txt")`),
					),
					Block("dependency",
						Labels("b"),
						Str("config_path", "../b"),
					),
					Expr("inputs", `{ name = dependency.b.inputs.name }`),
				).String(),
				`f:b/terragrunt.hcl:` + Doc(
					Block("terraform",
						Str("source", "github.com/some/repo"),
					),
					Expr("inputs", `{ name = "b" }`),
				).String(),
			},
			change: "shared.txt",
			want: RunExpected{
				Stdout: nljoin("a"),
			},
		},
		{
			// What the functions return is not needed to tell what the
			// module reads, so Terramate makes no call to AWS and needs no
			// credentials.
			name: "module that uses AWS identity functions in its locals and inputs",
			layout: []string{
				`f:shared.txt:content`,
				`f:a/terragrunt.hcl:` + Doc(
					Block("terraform",
						Str("source", "github.com/some/repo"),
					),
					Block("locals",
						Expr("shared", `file("../shared.txt")`),
						Expr("account", `get_aws_account_id()`),
					),
					Expr("inputs", `{
  account = local.account
  arn     = get_aws_caller_identity_arn()
}`),
				).String(),
				`f:b/terragrunt.hcl:` + Block("terraform",
					Str("source", "github.com/some/repo"),
				).String(),
			},
			change: "shared.txt",
			want: RunExpected{
				Stdout: nljoin("a"),
			},
		},
		{
			// A file whose path Terramate cannot determine is not tracked,
			// as before Terramate read Terragrunt configurations itself.
			name: "module that reads a file whose path cannot be determined",
			layout: []string{
				`f:shared.txt:content`,
				`f:a/terragrunt.hcl:` + undeterminedRead,
				`f:b/terragrunt.hcl:` + Block("terraform",
					Str("source", "github.com/some/repo"),
				).String(),
			},
			change: "data/123456789012.txt",
			want:   RunExpected{},
		},
		{
			// The files whose paths it can determine are tracked.
			name: "module that reads a file whose path cannot be determined and a file that changed",
			layout: []string{
				`f:shared.txt:content`,
				`f:a/terragrunt.hcl:` + undeterminedRead,
				`f:b/terragrunt.hcl:` + Block("terraform",
					Str("source", "github.com/some/repo"),
				).String(),
			},
			change: "shared.txt",
			want: RunExpected{
				Stdout: nljoin("a"),
			},
		},
		{
			// try falls back once the file is gone, so the module reads
			// another value.
			name: "module that finds a file in try that is deleted",
			layout: []string{
				`f:env.hcl:locals {}`,
				`f:a/terragrunt.hcl:` + tryEnv,
				`f:b/terragrunt.hcl:` + Block("terraform",
					Str("source", "github.com/some/repo"),
				).String(),
			},
			change: "env.hcl",
			remove: true,
			want: RunExpected{
				Stdout: nljoin("a"),
			},
		},
		{
			name: "module that does not find a file in try that is added",
			layout: []string{
				`f:a/terragrunt.hcl:` + tryEnv,
				`f:b/terragrunt.hcl:` + Block("terraform",
					Str("source", "github.com/some/repo"),
				).String(),
			},
			change: "env.hcl",
			want: RunExpected{
				Stdout: nljoin("a"),
			},
		},
		{
			// The module does not look for the file there.
			name: "module that does not find a file in try with the file added elsewhere",
			layout: []string{
				`f:a/terragrunt.hcl:` + tryEnv,
				`f:b/terragrunt.hcl:` + Block("terraform",
					Str("source", "github.com/some/repo"),
				).String(),
			},
			change: "other/env.hcl",
			want:   RunExpected{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree(tc.layout)

			cli := NewCLI(t, s.RootDir(), envWithoutAWSCredentials(t)...)
			AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
				Stdout: nljoin("Created stack /a", "Created stack /b"),
			})

			s.Git().CommitAll("create the stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			if tc.remove {
				test.RemoveFile(t, s.RootDir(), tc.change)
			} else {
				test.WriteFile(t, s.RootDir(), tc.change, "changed")
			}
			s.Git().CommitAll("change a file")

			AssertRunResult(t, cli.Run("list", "--changed"), tc.want)
		})
	}
}

// tryEnv is a Terragrunt module that reads the file env.hcl of a parent
// folder, if there is one.
const tryEnv = `terraform {
  source = "github.com/some/repo"
}

locals {
  env = try(read_terragrunt_config(find_in_parent_folders("env.hcl")), null)
}
`

// find_in_parent_folders looks at the folders above the module, from the
// nearest one, and finds the first file there. A file that it looks at
// before the one it finds changes what it finds, if it is added or was
// deleted. The file that it finds is read. A file above it is not.
func TestListChangedTerragruntStacksFindingFilesInParentFolders(t *testing.T) {
	t.Parallel()

	type change struct {
		path   string
		remove bool
	}
	type testcase struct {
		name    string
		layout  []string
		changes []change
		want    RunExpected
	}

	const module = `terraform {
  source = "github.com/some/repo"
}

locals {
  region = read_terragrunt_config(find_in_parent_folders("region.hcl"))
}
`
	units := []string{
		`f:envs/a/terragrunt.hcl:` + module,
		`f:envs/b/terragrunt.hcl:` + Block("terraform",
			Str("source", "github.com/some/repo"),
		).String(),
	}
	changedA := RunExpected{Stdout: nljoin("envs/a")}

	for _, tc := range []testcase{
		{
			name:    "the file that is found is edited",
			layout:  []string{`f:region.hcl:locals {}`, `f:envs/region.hcl:locals {}`},
			changes: []change{{path: "envs/region.hcl"}},
			want:    changedA,
		},
		{
			name:    "a file above the one that is found is edited",
			layout:  []string{`f:region.hcl:locals {}`, `f:envs/region.hcl:locals {}`},
			changes: []change{{path: "region.hcl"}},
			want:    RunExpected{},
		},
		{
			name:    "the file that was found is deleted, and one above is found",
			layout:  []string{`f:region.hcl:locals {}`, `f:envs/region.hcl:locals {}`},
			changes: []change{{path: "envs/region.hcl", remove: true}},
			want:    changedA,
		},
		{
			name:    "a file is added before the one that was found",
			layout:  []string{`f:region.hcl:locals {}`},
			changes: []change{{path: "envs/region.hcl"}},
			want:    changedA,
		},
		{
			name:    "the file that was found is deleted, and one above is added",
			layout:  []string{`f:envs/region.hcl:locals {}`},
			changes: []change{{path: "envs/region.hcl", remove: true}, {path: "region.hcl"}},
			want:    changedA,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree(append(tc.layout, units...))

			cli := NewCLI(t, s.RootDir(), envWithoutAWSCredentials(t)...)
			AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
				Stdout: nljoin("Created stack /envs/a", "Created stack /envs/b"),
			})
			s.Git().CommitAll("create the stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			for _, c := range tc.changes {
				if c.remove {
					test.RemoveFile(t, s.RootDir(), c.path)
				} else {
					test.WriteFile(t, s.RootDir(), c.path, "locals {}\n# changed")
				}
			}
			s.Git().CommitAll("change files")

			AssertRunResult(t, cli.Run("list", "--changed"), tc.want)
		})
	}
}

// A file whose path needs the output of a command is tracked, as before
// Terramate read Terragrunt configurations itself: the command runs, also
// when no other fact needs it.
func TestListChangedTerragruntStacksReadingAFileThatACommandNames(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		change string
		want   RunExpected
	}{
		{change: "data/prod.txt", want: RunExpected{Stdout: nljoin("a")}},
		{change: "data/dev.txt", want: RunExpected{}},
	} {
		t.Run(tc.change, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree([]string{
				"s:a",
				`f:a/terragrunt.hcl:terraform {
  source = "github.com/some/repo"
}

locals {
  name = run_cmd("--terragrunt-quiet", "` + filepath.ToSlash(HelperPath) + `", "echo", "prod")
  data = file("../data/${local.name}.txt")
}
`,
				"f:data/prod.txt:prod",
				"f:data/dev.txt:dev",
			})
			s.Git().CommitAll("create the stack")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			test.WriteFile(t, s.RootDir(), tc.change, "changed")
			s.Git().CommitAll("change a file")

			cli := NewCLI(t, s.RootDir(), envWithoutAWSCredentials(t)...)
			AssertRunResult(t, cli.Run("list", "--changed"), tc.want)
		})
	}
}

// A Terragrunt module whose relative local source is not a directory fails
// change detection, as before Terramate read Terragrunt configurations
// itself. An absolute source that does not exist is not taken as a local
// source, so it is not checked.
func TestListChangedTerragruntStacksWithMissingSource(t *testing.T) {
	t.Parallel()

	type testcase struct {
		name string

		// source is the source of the module a. Its %s is the root of the
		// project.
		source string

		// exists tells if the source has a file before the change.
		exists bool

		// remove tells if the change deletes the source, as git does: with
		// the folders that it leaves empty. Else the change writes an
		// unrelated file.
		remove bool

		want RunExpected
	}

	notDir := func(path string) RunExpected {
		return RunExpected{
			Status: 1,
			StderrRegex: regexp.QuoteMeta(`listing changed stacks error: checking if Terragrunt module changes: `+
				`checking if Terraform module changes (in Terragrunt context): "source" path "`) +
				`.*` + regexp.QuoteMeta(path+`" is not a directory`),
		}
	}

	for _, tc := range []testcase{
		{
			name:   "relative source that does not exist",
			source: "../modules/vpc",
			want:   notDir("/modules/vpc"),
		},
		{
			name:   "absolute source that does not exist",
			source: "%s/modules/vpc",
			want:   RunExpected{},
		},
		{
			name:   "relative source that is a file",
			source: "../modules/vpc/main.tf",
			exists: true,
			want:   notDir("/modules/vpc/main.tf"),
		},
		{
			name:   "relative source that is deleted",
			source: "../modules/vpc",
			exists: true,
			remove: true,
			want:   notDir("/modules/vpc"),
		},
		{
			name:   "absolute source that is deleted",
			source: "%s/modules/vpc",
			exists: true,
			remove: true,
			want:   RunExpected{},
		},
		{
			name:   "source that is a file and is deleted",
			source: "../modules/vpc/main.tf",
			exists: true,
			remove: true,
			want:   notDir("/modules/vpc/main.tf"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			source := tc.source
			if strings.Contains(source, "%s") {
				source = strings.ReplaceAll(source, "%s", filepath.ToSlash(s.RootDir()))
			}
			layout := []string{
				`f:a/terragrunt.hcl:` + Block("terraform",
					Str("source", source),
				).String(),
				`f:b/terragrunt.hcl:` + Block("terraform",
					Str("source", "github.com/some/repo"),
				).String(),
			}
			if tc.exists {
				layout = append(layout, `f:modules/vpc/main.tf:# vpc`)
			}
			s.BuildTree(layout)

			cli := NewCLI(t, s.RootDir(), envWithoutAWSCredentials(t)...)
			AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
				Stdout: nljoin("Created stack /a", "Created stack /b"),
			})

			s.Git().CommitAll("create the stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			if tc.remove {
				test.RemoveAll(t, filepath.Join(s.RootDir(), "modules"))
			} else {
				test.WriteFile(t, s.RootDir(), "other.txt", "changed")
			}
			s.Git().CommitAll("change a file")

			AssertRunResult(t, cli.Run("list", "--changed"), tc.want)
		})
	}
}

// Terramate loads a Terragrunt module with an empty command line, as the
// embedded Terragrunt library did: get_terraform_command() returns "" and
// get_terraform_cli_args() returns []. A source built from them is known, so
// the module changes with the files of that source only.
func TestListChangedTerragruntStacksWithASourceFromTheCommandLine(t *testing.T) {
	t.Parallel()

	type testcase struct {
		name   string
		change string
		args   []string
		want   RunExpected
	}
	for _, tc := range []testcase{
		{
			name:   "unrelated change",
			change: "other.txt",
		},
		{
			name:   "change of the module of another stack",
			change: "modules/vpc/main.tf",
			want:   RunExpected{Stdout: nljoin("a", "b", "d")},
		},
		{
			name:   "change of a module that only the command would select",
			change: "modules/plan/main.tf",
			want:   RunExpected{Stdout: nljoin("a", "d")},
		},
		{
			name:   "dependents",
			change: "other.txt",
			args:   []string{"--include-all-dependents"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree([]string{
				`f:a/terragrunt.hcl:terraform {
  source = "../modules//${get_terraform_command()}"
}
`,
				`f:b/terragrunt.hcl:` + Block("terraform",
					Str("source", "../modules/vpc"),
				).String(),
				`f:c/terragrunt.hcl:` + Doc(
					Block("terraform",
						Str("source", "github.com/some/repo"),
					),
					Block("dependency",
						Labels("a"),
						Str("config_path", "../a"),
					),
				).String(),
				`f:d/terragrunt.hcl:terraform {
  source = "../modules//${join("", get_terraform_cli_args())}"
}
`,
				`f:modules/plan/main.tf:# plan`,
				`f:modules/vpc/main.tf:# vpc`,
			})

			cli := NewCLI(t, s.RootDir(), envWithoutAWSCredentials(t)...)
			AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
				Stdout: nljoin("Created stack /a", "Created stack /b", "Created stack /c", "Created stack /d"),
			})

			s.Git().CommitAll("create the stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			test.WriteFile(t, s.RootDir(), tc.change, "changed")
			s.Git().CommitAll("change a file")

			AssertRunResult(t, cli.Run(append([]string{"list", "--changed"}, tc.args...)...), tc.want)
		})
	}
}

// A Terragrunt module whose source Terramate cannot determine, as one built
// from the outputs of a dependency, is an error, as it was for the embedded
// Terragrunt library: creating the stacks and change detection fail.
func TestListChangedTerragruntStacksWithUnknownSource(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		`f:a/terragrunt.hcl:` + Doc(
			Block("dependency",
				Labels("b"),
				Str("config_path", "../b"),
			),
		).String() + `
terraform {
  source = "../modules//${dependency.b.outputs.name}"
}
`,
		`f:b/terragrunt.hcl:` + Block("terraform",
			Str("source", "../modules/vpc"),
		).String(),
		`f:modules/vpc/main.tf:# vpc`,
	})

	cli := NewCLI(t, s.RootDir(), envWithoutAWSCredentials(t)...)
	const reason = `cannot determine terraform.source: the outputs and inputs of a dependency are not known to Terramate`
	AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
		Status:      1,
		StderrRegex: reason,
	})

	s.BuildTree([]string{`s:a`, `s:b`})
	s.Git().CommitAll("create the stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("change")
	test.WriteFile(t, s.RootDir(), "other.txt", "changed")
	s.Git().CommitAll("change a file")

	AssertRunResult(t, cli.Run("list", "--changed"), RunExpected{
		Status:      1,
		StderrRegex: `listing changed stacks error: loading Terragrunt module: .*` + reason,
	})
}

// A cycle between Terragrunt modules is an error where Terramate orders them,
// which is when it creates the stacks. The commands that only read the
// modules work.
func TestListChangedTerragruntStacksWithDependencyCycle(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		`s:a`,
		`s:b`,
		`f:shared.txt:content`,
		`f:a/terragrunt.hcl:` + Doc(
			Block("terraform",
				Str("source", "github.com/some/repo"),
			),
			Block("locals",
				Expr("shared", `file("../shared.txt")`),
			),
			Block("dependency",
				Labels("b"),
				Str("config_path", "../b"),
			),
		).String(),
		`f:b/terragrunt.hcl:` + Doc(
			Block("terraform",
				Str("source", "github.com/some/repo"),
			),
			Block("dependency",
				Labels("a"),
				Str("config_path", "../a"),
			),
		).String(),
	})

	s.Git().CommitAll("create the stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("change")
	test.WriteFile(t, s.RootDir(), "shared.txt", "changed")
	s.Git().CommitAll("change a file")

	cli := NewCLI(t, s.RootDir())
	AssertRunResult(t, cli.Run("list", "--changed"), RunExpected{
		Stdout: nljoin("a"),
	})
	AssertRunResult(t, cli.Run("list", "--changed", "--include-all-dependencies"), RunExpected{
		Stdout: nljoin("a", "b"),
	})
	AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
		Status:      1,
		StderrRegex: "Found a dependency cycle between modules",
	})
}

// A Terragrunt module can read a directory through a symbolic link. Change
// detection does not follow the link, as before Terramate read Terragrunt
// configurations itself: a change below its target does not change the
// module, and a link that cannot be followed is no error and no warning.
func TestListChangedTerragruntStacksReadingSymlinkedDirectories(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink tests not supported on Windows")
	}
	t.Parallel()

	type testcase struct {
		name   string
		layout []string
		// links maps a link to its target, relative to the link.
		links map[string]string
		// outsideLink is a link to a directory outside of the project.
		outsideLink string
		change      string
		// remove is a directory to delete, instead of a file to change.
		remove string
	}

	const readsData = `terraform {
  source = "github.com/some/repo"
}

locals {
  files = fileset("${get_terragrunt_dir()}/data", "*.yaml")
}
`
	for _, tc := range []testcase{
		{
			name: "fileset of a symlinked directory",
			layout: []string{
				`s:stack`,
				`f:stack/terragrunt.hcl:` + readsData,
				`f:shared/data/x.yaml:x: 1`,
			},
			links:  map[string]string{"stack/data": "../shared/data"},
			change: "shared/data/x.yaml",
		},
		{
			name: "fileset of a symlinked directory whose last file was deleted",
			layout: []string{
				`s:stack`,
				`f:stack/terragrunt.hcl:` + readsData,
				`f:shared/data/x.yaml:x: 1`,
				`f:shared/other/y.yaml:y: 1`,
			},
			links:  map[string]string{"stack/data": "../shared/data"},
			remove: "shared/data",
		},
		{
			name: "fileset of a symlinked module whose source changed",
			layout: []string{
				`s:stack`,
				`f:stack/terragrunt.hcl:terraform {
  source = "github.com/some/repo"
}

locals {
  files = fileset("${get_terragrunt_dir()}/../vpc", "*.hcl")
}
`,
				`f:units/vpc/terragrunt.hcl:terraform {
  source = "../../modules/vpc"
}
`,
				`f:modules/vpc/main.tf:# vpc`,
			},
			links:  map[string]string{"vpc": "units/vpc"},
			change: "modules/vpc/main.tf",
		},
		{
			name: "fileset of a symlinked directory that loops",
			layout: []string{
				`s:stack`,
				`f:stack/terragrunt.hcl:` + readsData,
				`f:other.txt:other`,
			},
			links:  map[string]string{"stack/data": "data"},
			change: "other.txt",
		},
		{
			name: "fileset of a directory linked outside of the project",
			layout: []string{
				`s:stack`,
				`f:stack/terragrunt.hcl:` + readsData,
				`f:other.txt:other`,
			},
			outsideLink: "stack/data",
			change:      "other.txt",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree(tc.layout)
			for link, target := range tc.links {
				assert.NoError(t, os.Symlink(target, filepath.Join(s.RootDir(), link)))
			}
			if tc.outsideLink != "" {
				outside := test.TempDir(t)
				test.WriteFile(t, outside, "x.yaml", "x: 1")
				assert.NoError(t, os.Symlink(outside, filepath.Join(s.RootDir(), tc.outsideLink)))
			}
			s.Git().CommitAll("create the stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			if tc.remove != "" {
				assert.NoError(t, os.RemoveAll(filepath.Join(s.RootDir(), tc.remove)))
			} else {
				test.WriteFile(t, s.RootDir(), tc.change, "# changed")
			}
			s.Git().CommitAll("change a file")

			cli := NewCLI(t, s.RootDir(), envWithoutAWSCredentials(t)...)
			AssertRunResult(t, cli.Run("list", "--changed"), RunExpected{})
		})
	}
}

// envWithoutAWSCredentials returns the environment of the test process for a
// command that must work without access to AWS: it has no AWS setting, and a
// call to AWS would find no credentials.
func envWithoutAWSCredentials(t *testing.T) []string {
	t.Helper()
	var env []string
	for _, kv := range RemoveEnv(os.Environ(), "CI", "GITHUB_ACTIONS", "GITHUB_TOKEN") {
		if !strings.HasPrefix(kv, "AWS_") {
			env = append(env, kv)
		}
	}
	missing := filepath.Join(test.TempDir(t), "missing")
	return append(env,
		"AWS_EC2_METADATA_DISABLED=true",
		"AWS_CONFIG_FILE="+missing,
		"AWS_SHARED_CREDENTIALS_FILE="+missing,
	)
}

// Terragrunt calls AWS for the account of the source, so Terramate calls it
// too: the module of the account is the source of the stack.
func TestListChangedTerragruntStacksWithTheSourceOfTheAWSAccount(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/xml")
		_, _ = io.WriteString(w, `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">`+
			`<GetCallerIdentityResult><Arn>arn:aws:iam::123456789012:user/tester</Arn>`+
			`<UserId>AIDATESTER</UserId><Account>123456789012</Account></GetCallerIdentityResult>`+
			`<ResponseMetadata><RequestId>test</RequestId></ResponseMetadata></GetCallerIdentityResponse>`)
	}))
	t.Cleanup(sts.Close)

	s := sandbox.New(t)
	s.BuildTree([]string{
		`f:modules/123456789012/main.tf:# the account`,
		`f:modules/210987654321/main.tf:# another account`,
		`f:a/terragrunt.hcl:` + Block("terraform",
			Expr("source", `"../modules/${get_aws_account_id()}"`),
		).String(),
		`f:b/terragrunt.hcl:` + Block("terraform",
			Str("source", "../modules/210987654321"),
		).String(),
	})

	cli := NewCLI(t, s.RootDir(), append(envWithoutAWSCredentials(t),
		"AWS_ACCESS_KEY_ID=AKIATESTER",
		"AWS_SECRET_ACCESS_KEY=secret",
		"AWS_REGION=eu-central-1",
		"AWS_ENDPOINT_URL_STS="+sts.URL,
	)...)
	AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
		Stdout: nljoin("Created stack /a", "Created stack /b"),
	})
	s.Git().CommitAll("create the stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("change")

	test.WriteFile(t, s.RootDir(), "modules/123456789012/main.tf", "changed")
	s.Git().CommitAll("change the module of the account")
	before := calls.Load()
	AssertRunResult(t, cli.Run("list", "--changed"), RunExpected{
		Stdout: nljoin("a"),
	})
	// One call for the command.
	assert.EqualInts(t, int(before)+1, int(calls.Load()))

	// Without credentials, the call fails, and so does Terragrunt.
	AssertRunResult(t, NewCLI(t, s.RootDir(), envWithoutAWSCredentials(t)...).Run("list", "--changed"), RunExpected{
		Status:      1,
		StderrRegex: `calling AWS for get_aws_account_id`,
	})
}

// Terramate runs Terragrunt with the variables of terramate.config.run.env
// and with the feature flags of the command, so a module reads the files that
// they select.
func TestListChangedTerragruntStacksInTheEnvironmentOfTerragrunt(t *testing.T) {
	t.Parallel()

	const tgConfig = `
feature "env" {
  default = "dev"
}

locals {
  data     = file("../data/${get_env("TM_TEST_TG_DATA", "dev")}.txt")
  settings = file("../settings/${feature.env.value}.txt")
}

terraform {
  source = "github.com/some/repo"
}
`
	const runEnv = `TM_TEST_TG_DATA = "prod"`

	// includeConfig includes the file of the directory include that the
	// variable TM_TEST_TG_INCLUDE names, or the file named by def.
	includeConfig := func(def string, rest string) string {
		return `
include "env" {
  path = "${get_terragrunt_dir()}/../include/${get_env("TM_TEST_TG_INCLUDE", "` + def + `")}.hcl"
}
` + rest
	}
	const source = `
terraform {
  source = "github.com/some/repo"
}
`
	const incompleteWarning = `Terragrunt file .* is an incomplete root module`

	// The command prints "<stack>: <value>" of a variable, and nothing if it
	// is not set. Its output is a part of the source, so it runs.
	const command = `run_cmd("--terragrunt-quiet", "HELPER", "env", "ROOTDIR", "TM_TEST_TG_DATA")`
	const commandConfig = `
locals {
  data = coalesce(replace(` + command + `, "/^.*: /", ""), "dev")
  file = file("../data/${local.data}.txt")
}

terraform {
  source = "github.com/some/repo//${local.data}"
}
`

	// includedConfig is a configuration that finds no file in the
	// environment of Terramate, and that another module includes.
	const includedConfig = `
locals {
  cfg  = read_terragrunt_config("${get_terragrunt_dir()}/${get_env("TM_TEST_TG_DATA", "dev")}.hcl")
  data = file("${get_terragrunt_dir()}/../data/${local.cfg.locals.name}.txt")
}

terraform {
  source = "github.com/some/repo//${local.cfg.locals.name}"
}
`
	includedFiles := []string{
		// The configuration of app finds no file in the
		// environment of Terramate, but other finds one.
		`f:app/prod.hcl:locals { name = "prod" }`,
		"s:other",
		`f:other/terragrunt.hcl:include "app" {
  path = "../app/terragrunt.hcl"
}
`,
		`f:other/dev.hcl:locals { name = "dev" }`,
		`f:other/prod.hcl:locals { name = "prod" }`,
	}

	for _, tc := range []struct {
		name    string
		config  string
		runEnv  string
		change  string
		command []string
		want    []string

		// files are more files of the repository.
		files []string

		// eval tells if the command is evaluated in each stack, with
		// --eval.
		eval bool

		// wantErr is the error that the command fails with.
		wantErr string

		// warns tells if the module is reported as an incomplete root
		// module.
		warns bool

		// warning is a warning that the command prints.
		warning string

		// pathHelper tells if HELPER is the name of a copy of the helper
		// that only BINDIR, the PATH of run.env, has.
		pathHelper bool
	}{
		{
			name:   "file that run.env selects",
			change: "data/prod.txt",
			want:   []string{"app"},
		},
		{
			name:   "file that run.env does not select",
			change: "data/dev.txt",
		},
		{
			name:    "file that the feature flags of the command select",
			change:  "settings/qa.txt",
			command: []string{"terragrunt", "plan", "--feature=env=qa"},
			want:    []string{"app"},
		},
		{
			name:   "file that the default of a feature flag selects",
			change: "settings/dev.txt",
			want:   []string{"app"},
		},
		{
			name:    "file that the default of a feature flag selects, set by the command",
			change:  "settings/dev.txt",
			command: []string{"terragrunt", "plan", "--feature", "env=qa"},
		},
		{
			name:   "file that the feature flags of run.env select",
			runEnv: `TG_FEATURE = "env=qa"`,
			change: "settings/qa.txt",
			want:   []string{"app"},
		},
		{
			name:    "file that the feature flags of run.env select, overridden by the command",
			runEnv:  `TG_FEATURE = "env=qa"`,
			change:  "settings/qa.txt",
			command: []string{"terragrunt", "plan", "--feature=env=dev"},
		},
		{
			name:    "file that the evaluated feature flags of the command select",
			files:   []string{`f:globals.tm:globals { env = "qa" }`},
			change:  "settings/qa.txt",
			command: []string{"terragrunt", "plan", "--feature=env=${global.env}"},
			eval:    true,
			want:    []string{"app"},
		},
		{
			name:    "file that the default of a feature flag selects, set by the evaluated command",
			files:   []string{`f:globals.tm:globals { env = "qa" }`},
			change:  "settings/dev.txt",
			command: []string{"terragrunt", "plan", "--feature", "${global.env == \"qa\" ? \"env=qa\" : \"env=dev\"}"},
			eval:    true,
		},
		{
			// The module is the one of the environment of Terramate, as
			// before Terramate read the feature flags, so the stack changed.
			// The command fails to evaluate there.
			name:    "feature flags of the command that fail to evaluate",
			change:  "data/dev.txt",
			command: []string{"terragrunt", "plan", "--feature=env=${global.env}"},
			eval:    true,
			wantErr: `unable to evaluate command`,
		},
		{
			name: "file that a variable selects, whose name run.env selects",
			config: `
locals {
  data = file("../data/${get_env(get_env("TM_TEST_TG_SELECTOR", "TM_TEST_TG_DEFAULT"), "dev")}.txt")
}
` + source,
			runEnv: `TM_TEST_TG_SELECTOR = "TM_TEST_TG_DATA"
        TM_TEST_TG_DATA = "prod"`,
			change: "data/prod.txt",
			want:   []string{"app"},
		},
		{
			name: "module whose source only run.env sets",
			config: `
locals {
  data = file("../data/prod.txt")
}

terraform {
  source = get_env("TM_TEST_TG_SOURCE")
}
`,
			runEnv: `TM_TEST_TG_SOURCE = "github.com/some/repo"`,
			change: "data/prod.txt",
			want:   []string{"app"},
		},
		{
			name:   "module that only run.env makes a module",
			config: includeConfig("none", ""),
			runEnv: `TM_TEST_TG_INCLUDE = "module"`,
			change: "include/module.hcl",
			want:   []string{"app"},
		},
		{
			name:   "module that run.env makes no module",
			config: includeConfig("module", ""),
			runEnv: `TM_TEST_TG_INCLUDE = "none"`,
			change: "include/module.hcl",
			warns:  true,
		},
		{
			name:   "module that another module includes, that only run.env makes a module",
			config: includedConfig,
			files:  includedFiles,
			change: "data/prod.txt",
			want:   []string{"app", "other"},
		},
		{
			name:   "file that another module includes, that run.env makes no module",
			config: includedConfig,
			files:  includedFiles,
			runEnv: `TM_TEST_TG_DATA = "dev"`,
			change: "data/dev.txt",
			want:   []string{"other"},
		},
		{
			name:   "file that another module includes, that fails differently in the env of its stack",
			config: includedConfig,
			// The configuration of app reads app/broken.hcl in its
			// environment, which does not exist either.
			files: append([]string{
				`f:app/env.tm:terramate {
  config {
    run {
      env {
        TM_TEST_TG_DATA = "broken"
      }
    }
  }
}
`,
			}, includedFiles...),
			// The file of app is still only a part of the module of other,
			// as in the environment of Terramate.
			change: "data/prod.txt",
			want:   []string{"other"},
		},
		{
			// The module is the one of the environment of Terramate, as
			// before Terramate read run.env, which fails to evaluate. It
			// reads settings/dev.txt.
			name:   "module that looks up a variable of run.env that fails to evaluate",
			runEnv: `TM_TEST_TG_DATA = global.missing`,
			change: "settings/qa.txt",
		},
		{
			name:   "module that looks up a variable of run.env that fails to evaluate, with a file it reads changed",
			runEnv: `TM_TEST_TG_DATA = global.missing`,
			change: "settings/dev.txt",
			want:   []string{"app"},
		},
		{
			// The configuration includes include/missing.hcl in the
			// environment of its stack, which does not exist. The module is
			// the one of the environment of Terramate, which includes
			// include/module.hcl.
			name:   "module that fails only in the env of its stack",
			config: includeConfig("module", ""),
			runEnv: `TM_TEST_TG_INCLUDE = "missing"`,
			change: "settings/qa.txt",
		},
		{
			name:   "module that fails only in the env of its stack, with a file it includes changed",
			config: includeConfig("module", ""),
			runEnv: `TM_TEST_TG_INCLUDE = "missing"`,
			change: "include/module.hcl",
			want:   []string{"app"},
		},
		{
			name:   "file that a command selects with a variable of run.env",
			config: commandConfig,
			change: "data/prod.txt",
			want:   []string{"app"},
		},
		{
			name:   "file that a command does not select with a variable of run.env",
			config: commandConfig,
			change: "data/dev.txt",
		},
		{
			name:   "file that a command in the PATH of run.env selects",
			config: commandConfig,
			runEnv: `PATH = "BINDIR"
        TM_TEST_TG_DATA = "prod"`,
			change:     "data/prod.txt",
			want:       []string{"app"},
			pathHelper: true,
		},
		{
			// Terramate does not find the command in its own PATH, and
			// does not mark the stack as changed: Terragrunt finds it.
			name:   "file that a command in the PATH of run.env does not select",
			config: commandConfig,
			runEnv: `PATH = "BINDIR"
        TM_TEST_TG_DATA = "prod"`,
			change:     "data/dev.txt",
			pathHelper: true,
		},
		{
			name:    "file that feature flags of the command select in an include that run.env selects",
			config:  includeConfig("none", source),
			runEnv:  `TM_TEST_TG_INCLUDE = "features"`,
			change:  "settings/qa.txt",
			command: []string{"terragrunt", "plan", "--feature=env=qa"},
			want:    []string{"app"},
		},
		{
			name:    "file that the default of a feature flag selects in an include that run.env selects, set by the command",
			config:  includeConfig("none", source),
			runEnv:  `TM_TEST_TG_INCLUDE = "features"`,
			change:  "settings/dev.txt",
			command: []string{"terragrunt", "plan", "--feature=env=qa"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			config := tc.config
			if config == "" {
				config = tgConfig
			}
			helper := filepath.ToSlash(HelperPath)
			bindir := t.TempDir()
			if tc.pathHelper {
				const name = "tm-test-tg-path-helper"
				helper = name
				exe, err := os.ReadFile(HelperPath)
				assert.NoError(t, err)
				assert.NoError(t, os.WriteFile(filepath.Join(bindir, name+filepath.Ext(HelperPath)), exe, 0o700))
			}
			replacer := strings.NewReplacer(
				"HELPER", helper,
				"ROOTDIR", filepath.ToSlash(s.RootDir()),
				"BINDIR", filepath.ToSlash(bindir),
			)
			config = replacer.Replace(config)
			env := tc.runEnv
			if env == "" {
				env = runEnv
			}
			env = replacer.Replace(env)
			layout := append([]string{
				"s:app",
				"f:app/terragrunt.hcl:" + config,
				"f:data/dev.txt:dev",
				"f:data/prod.txt:prod",
				"f:settings/dev.txt:dev",
				"f:settings/qa.txt:qa",
				"f:include/none.hcl:locals {}\n",
				"f:include/module.hcl:" + source,
				`f:include/features.hcl:
feature "env" {
  default = "dev"
}

inputs = {
  settings = file("../settings/${feature.env.value}.txt")
}
`,
				`f:terramate.tm:terramate {
  config {
    run {
      env {
        ` + env + `
      }
    }
  }
}
`,
			}, tc.files...)
			s.BuildTree(layout)
			s.Git().CommitAll("init")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			// A changed configuration stays valid.
			content := "changed"
			if strings.HasSuffix(tc.change, ".hcl") {
				content = source + "\n# changed\n"
			}
			s.RootEntry().CreateFile(tc.change, content)
			s.Git().CommitAll("change")

			cli := NewCLI(t, s.RootDir())
			if tc.command == nil {
				want := RunExpected{}
				if len(tc.want) > 0 {
					want.Stdout = nljoin(tc.want...)
				}
				if tc.warns {
					want.StderrRegexes = append(want.StderrRegexes, incompleteWarning)
				}
				if tc.warning != "" {
					want.StderrRegexes = append(want.StderrRegexes, tc.warning)
				}
				AssertRunResult(t, cli.Run("list", "--changed"), want)
				return
			}
			args := []string{"run", "--changed", "--dry-run"}
			if tc.eval {
				args = append(args, "--eval")
			}
			args = append(append(args, "--"), tc.command...)
			res := cli.Run(args...)
			if tc.wantErr != "" {
				want := RunExpected{Status: 1, IgnoreStdout: true, StderrRegexes: []string{tc.wantErr}}
				if tc.warning != "" {
					want.StderrRegexes = append(want.StderrRegexes, tc.warning)
				}
				AssertRunResult(t, res, want)
				return
			}
			AssertRunResult(t, res, RunExpected{IgnoreStdout: true, IgnoreStderr: true})
			ran := regexp.MustCompile(`(?m)^terramate: \(dry-run\) Entering stack in /app$`).MatchString(res.Stdout + res.Stderr)
			assert.IsTrue(t, ran == (len(tc.want) > 0), "want stack /app run: %t, got stdout:\n%s\nstderr:\n%s", len(tc.want) > 0, res.Stdout, res.Stderr)
		})
	}
}

// Terramate does not read Terragrunt stack files yet. A stack with a
// terragrunt.stack.hcl changes by the rules of any stack, as before
// Terramate read Terragrunt configurations itself: a change of a unit, a
// module or a file that the stack file uses elsewhere does not change it.
func TestListChangedTerragruntStackFiles(t *testing.T) {
	t.Parallel()

	stackFile := Block("unit",
		Labels("app"),
		Str("source", "../../units/app"),
		Str("path", "app"),
	).String()
	units := []string{
		`f:units/app/terragrunt.hcl:` + Block("terraform",
			Str("source", "../../modules/app"),
		).String(),
		`f:modules/app/main.tf:# module`,
	}
	readsProd := `terraform {
  source = "github.com/some/repo"
}
locals {
  files = fileset("${get_terragrunt_dir()}/../live/prod", "*.hcl")
}
`

	type testcase struct {
		name   string
		layout []string
		change string
		want   RunExpected
	}

	for _, tc := range []testcase{
		{
			name: "a change outside of the stack with a stack file",
			layout: append([]string{
				`s:live/prod`,
				`f:live/prod/terragrunt.stack.hcl:` + stackFile,
				`s:other`,
			}, units...),
			change: "modules/app/main.tf",
		},
		{
			name: "a change of the stack file",
			layout: append([]string{
				`s:live/prod`,
				`f:live/prod/terragrunt.stack.hcl:` + stackFile,
				`s:other`,
			}, units...),
			change: "live/prod/terragrunt.stack.hcl",
			want:   RunExpected{Stdout: nljoin("live/prod")},
		},
		{
			name: "a module that reads the directory of the stack with a stack file",
			layout: append([]string{
				`s:live/prod`,
				`f:live/prod/terragrunt.stack.hcl:` + stackFile,
				`s:a`,
				`f:a/terragrunt.hcl:` + readsProd,
			}, units...),
			change: "modules/app/main.tf",
		},
		{
			name: "a module that reads the directory of the module with a stack file",
			layout: append([]string{
				`s:live/prod`,
				`f:live/prod/terragrunt.stack.hcl:` + stackFile,
				`f:live/prod/terragrunt.hcl:` + Block("terraform",
					Str("source", "github.com/some/repo"),
				).String(),
				`s:a`,
				`f:a/terragrunt.hcl:` + readsProd,
			}, units...),
			change: "modules/app/main.tf",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree(tc.layout)
			s.Git().CommitAll("create the stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			test.WriteFile(t, s.RootDir(), tc.change, "# changed")
			s.Git().CommitAll("change a file")

			cli := NewCLI(t, s.RootDir())
			AssertRunResult(t, cli.Run("list", "--changed"), tc.want)
		})
	}
}

// Terramate reads terragrunt.hcl in a directory that also has a
// terragrunt.hcl.json, as Terragrunt 1.2.3 and later do, and warns that older
// versions read the other file. A stack configured only with a
// terragrunt.hcl.json is a Terragrunt stack, too.
func TestListChangedTerragruntConfigFileNames(t *testing.T) {
	t.Parallel()

	modules := []string{
		`f:modules/hcl/main.tf:# module`,
		`f:modules/json/main.tf:# module`,
	}
	hclConfig := Block("terraform", Str("source", "../modules/hcl")).String()
	const jsonConfig = `{"terraform": {"source": "../modules/json"}}`

	type testcase struct {
		name   string
		layout []string
		change string
		want   RunExpected
	}

	for _, tc := range []testcase{
		{
			name: "both files, a change to the module of terragrunt.hcl",
			layout: []string{
				`s:both`,
				`f:both/terragrunt.hcl:` + hclConfig,
				`f:both/terragrunt.hcl.json:` + jsonConfig,
			},
			change: "modules/hcl/main.tf",
			want: RunExpected{
				Stdout: nljoin("both"),
				StderrRegexes: []string{
					`Warning: Terramate reads terragrunt\.hcl and not terragrunt\.hcl\.json`,
					`Terragrunt before 1\.2\.3 reads terragrunt\.hcl\.json`,
				},
			},
		},
		{
			name: "only terragrunt.hcl.json, a change to its module",
			layout: []string{
				`s:json`,
				`f:json/terragrunt.hcl.json:` + jsonConfig,
			},
			change: "modules/json/main.tf",
			want: RunExpected{
				Stdout: nljoin("json"),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree(append(tc.layout, modules...))
			s.Git().CommitAll("create the stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			test.WriteFile(t, s.RootDir(), tc.change, "# changed")
			s.Git().CommitAll("change a file")

			cli := NewCLI(t, s.RootDir())
			AssertRunResult(t, cli.Run("list", "--changed"), tc.want)
		})
	}
}

// Terragrunt reads another configuration file than terragrunt.hcl in each
// unit if TG_CONFIG, TERRAGRUNT_CONFIG or --config names one. Terramate only
// reads the default names, so it warns.
func TestTerragruntOtherConfigFileWarning(t *testing.T) {
	t.Parallel()

	const warning = `Warning: Terramate only reads Terragrunt configurations named terragrunt\.hcl or terragrunt\.hcl\.json`

	type testcase struct {
		name   string
		layout []string
		env    []string
		args   []string
		want   RunExpected
	}

	stacks := []string{
		`s:a`,
		`f:a/main.hcl:` + Block("terraform", Str("source", "github.com/some/repo")).String(),
	}

	for _, tc := range []testcase{
		{
			name: "TG_CONFIG in the environment",
			env:  []string{"TG_CONFIG=main.hcl"},
			args: []string{"list", "--changed"},
			want: RunExpected{
				StderrRegexes: []string{warning, regexp.QuoteMeta(`The environment variable TG_CONFIG=main.hcl sets`)},
			},
		},
		{
			name: "TERRAGRUNT_CONFIG in the environment",
			env:  []string{"TERRAGRUNT_CONFIG=main.hcl"},
			args: []string{"list", "--changed"},
			want: RunExpected{
				StderrRegexes: []string{warning, regexp.QuoteMeta(`The environment variable TERRAGRUNT_CONFIG=main.hcl sets`)},
			},
		},
		{
			name: "TG_CONFIG in terramate.config.run.env",
			layout: []string{
				`f:terramate.tm.hcl:` + Terramate(
					Config(
						Block("run",
							Block("env",
								Str("TG_CONFIG", "main.hcl"),
							),
						),
					),
				).String(),
			},
			args: []string{"list", "--changed"},
			want: RunExpected{
				StderrRegexes: []string{warning, regexp.QuoteMeta(`The variable TG_CONFIG of terramate.config.run.env in / sets`)},
			},
		},
		{
			name: "--config in the command of terramate run",
			args: []string{"run", "--changed", "--", "terragrunt", "--config", "main.hcl", "plan"},
			want: RunExpected{
				IgnoreStdout:  true,
				StderrRegexes: []string{warning, regexp.QuoteMeta(`The option --config main.hcl of the command sets`)},
			},
		},
		{
			name: "--config without change detection",
			args: []string{"run", "--quiet", "--dry-run", "--", "terragrunt", "--config", "main.hcl", "plan"},
			want: RunExpected{
				IgnoreStdout: true,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree(append(tc.layout, stacks...))
			s.Git().CommitAll("create the stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")

			cli := NewCLI(t, s.RootDir(), append(RemoveEnv(os.Environ(), "TG_CONFIG", "TERRAGRUNT_CONFIG"), tc.env...)...)
			AssertRunResult(t, cli.Run(tc.args...), tc.want)
		})
	}
}

// With --eval, the warning about --config is about the command as it runs
// in each stack, whose program or configuration file can be interpolated.
func TestTerragruntOtherConfigFileWarningOfAnEvaluatedCommand(t *testing.T) {
	t.Parallel()

	const warning = `Warning: Terramate only reads Terragrunt configurations named terragrunt\.hcl or terragrunt\.hcl\.json`

	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "program that is interpolated",
			args: []string{"${global.program}", "--config", "main.hcl", "plan"},
			want: []string{warning, regexp.QuoteMeta(`The option --config main.hcl of the command sets`)},
		},
		{
			name: "configuration file that is interpolated",
			args: []string{"terragrunt", "--config=${global.config}", "plan"},
			want: []string{warning, regexp.QuoteMeta(`The option --config main.hcl of the command sets`)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree([]string{
				`s:a`,
				`f:a/globals.tm.hcl:` + Globals(
					Str("program", "terragrunt"),
					Str("config", "main.hcl"),
				).String(),
				`f:a/main.hcl:` + Block("terraform", Str("source", "github.com/some/repo")).String(),
			})
			s.Git().CommitAll("create the stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			s.RootEntry().CreateFile("a/changed.txt", "changed")
			s.Git().CommitAll("change the stack")

			cli := NewCLI(t, s.RootDir(), RemoveEnv(os.Environ(), "TG_CONFIG", "TERRAGRUNT_CONFIG")...)
			args := append([]string{"run", "--changed", "--dry-run", "--eval", "--"}, tc.args...)
			AssertRunResult(t, cli.Run(args...), RunExpected{
				IgnoreStdout:  true,
				StderrRegexes: tc.want,
			})
		})
	}
}

// With --eval, a --config value that is not interpolated is warned about
// before the command is evaluated, so also when no stack is selected, and
// only once. An interpolated value is only known in a stack that runs the
// command.
func TestTerragruntOtherConfigFileWarningOfAnEvaluatedCommandWithoutStacks(t *testing.T) {
	t.Parallel()

	const warning = `Warning: Terramate only reads Terragrunt configurations named terragrunt\.hcl or terragrunt\.hcl\.json`

	for _, tc := range []struct {
		name string
		// change is the file that the branch changes.
		change string
		args   []string
		// wantWarnings is how many times the warning is printed.
		wantWarnings int
	}{
		{
			name:         "configuration file that is not interpolated and no stack",
			change:       "other.txt",
			args:         []string{"terragrunt", "--config", "main.hcl", "plan"},
			wantWarnings: 1,
		},
		{
			name:         "configuration file that is not interpolated and a stack",
			change:       "a/changed.txt",
			args:         []string{"terragrunt", "--config=main.hcl", "plan"},
			wantWarnings: 1,
		},
		{
			name:         "configuration file that is interpolated and no stack",
			change:       "other.txt",
			args:         []string{"terragrunt", "--config", "${global.config}", "plan"},
			wantWarnings: 0,
		},
		{
			name:         "configuration file that is a template directive and no stack",
			change:       "other.txt",
			args:         []string{"terragrunt", "--config", `%{if true}main.hcl%{endif}`, "plan"},
			wantWarnings: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree([]string{
				`s:a`,
				`f:a/globals.tm.hcl:` + Globals(Str("config", "main.hcl")).String(),
				`f:a/main.hcl:` + Block("terraform", Str("source", "github.com/some/repo")).String(),
			})
			s.Git().CommitAll("create the stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			s.RootEntry().CreateFile(tc.change, "changed")
			s.Git().CommitAll("change a file")

			cli := NewCLI(t, s.RootDir(), RemoveEnv(os.Environ(), "TG_CONFIG", "TERRAGRUNT_CONFIG")...)
			args := append([]string{"run", "--changed", "--dry-run", "--eval", "--"}, tc.args...)
			res := cli.Run(args...)
			AssertRunResult(t, res, RunExpected{IgnoreStdout: true, IgnoreStderr: true})
			got := len(regexp.MustCompile(warning).FindAllStringIndex(res.Stderr, -1))
			assert.EqualInts(t, tc.wantWarnings, got, "warnings in stderr:\n%s", res.Stderr)
			if tc.wantWarnings > 0 {
				assert.IsTrue(t, strings.Contains(res.Stderr, `The option --config main.hcl of the command sets`),
					"stderr:\n%s", res.Stderr)
			}
		})
	}
}

func TestRunEvalSelectsStacksWhoseFeatureFlagsFailToEvaluateElsewhere(t *testing.T) {
	t.Parallel()

	// The module of app uses a feature flag, so the feature flags of the
	// command are asked for app, which does not change and has no globals.
	// Where they fail to evaluate, the module of app is the one of the
	// environment of Terramate, as before Terramate read the feature flags,
	// so app does not change and the command is not evaluated there.
	const appConfig = `
feature "env" {
  default = "dev"
}

locals {
  settings = file("../settings/${feature.env.value}.txt")
}

terraform {
  source = "github.com/some/repo"
}
`
	const source = `
terraform {
  source = "github.com/some/repo"
}
`
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "command that does not run Terragrunt",
			args: []string{"--", "echo", "${global.message}"},
			want: []string{"sel"},
		},
		{
			name: "Terragrunt command with an argument that fails elsewhere and sets no feature flag",
			args: []string{"--", "terragrunt", "plan", "--feature=env=qa", "-var=msg=${global.message}"},
			want: []string{"sel"},
		},
		{
			name: "Terragrunt command with feature flags after the arguments of Terraform",
			args: []string{"--", "terragrunt", "plan", "--", "--feature=env=${global.env}"},
			want: []string{"sel"},
		},
		{
			name: "Terragrunt command whose feature flags fail to evaluate in a stack that is filtered out",
			args: []string{"--tags=sel", "--", "terragrunt", "plan", "--feature", "env=${global.env}"},
			want: []string{"sel"},
		},
		{
			name: "Terragrunt command whose feature flags fail to evaluate in a stack that did not change",
			args: []string{"--", "terragrunt", "plan", "--feature=env=${global.env}"},
			want: []string{"sel"},
		},
		{
			name: "Terragrunt command whose feature flags fail to evaluate in a stack that a dependency filter looks at",
			args: []string{"--tags=sel", "--include-all-dependents", "--", "terragrunt", "plan", "--feature=env=${global.env}"},
			want: []string{"sel"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree([]string{
				"s:app",
				"f:app/terragrunt.hcl:" + appConfig,
				"s:sel:tags=[\"sel\"]",
				"f:sel/terragrunt.hcl:" + source,
				`f:sel/globals.tm:globals {
  message = "hello"
  env     = "qa"
}
`,
				"f:settings/dev.txt:dev",
				"f:settings/qa.txt:qa",
			})
			s.Git().CommitAll("init")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			s.RootEntry().CreateFile("sel/changed.txt", "changed")
			s.Git().CommitAll("change")

			cli := NewCLI(t, s.RootDir())
			args := append([]string{"run", "--changed", "--dry-run", "--eval"}, tc.args...)
			res := cli.Run(args...)
			AssertRunResult(t, res, RunExpected{IgnoreStdout: true, IgnoreStderr: true})
			entered := regexp.MustCompile(`(?m)^terramate: \(dry-run\) Entering stack in /(\w+)$`).FindAllStringSubmatch(res.Stdout+res.Stderr, -1)
			var ran []string
			for _, m := range entered {
				ran = append(ran, m[1])
			}
			assert.EqualStrings(t, strings.Join(tc.want, ","), strings.Join(ran, ","))
		})
	}
}
