// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package core_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	. "github.com/terramate-io/terramate/e2etests/internal/runner"
	"github.com/terramate-io/terramate/test"
	. "github.com/terramate-io/terramate/test/hclwrite/hclutils"
	"github.com/terramate-io/terramate/test/sandbox"
)

func TestListChangedTerragruntStacks(t *testing.T) {
	t.Parallel()

	// undeterminedRead reads a file whose path Terramate cannot determine.
	const undeterminedRead = `terraform {
  source = "github.com/some/repo"
}

inputs = {
  doc = file("${get_aws_account_id()}.txt")
}
`

	type testcase struct {
		name   string
		layout []string

		// change is the file that changes after the stacks of the Terragrunt
		// modules were created and committed.
		change string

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
			// Terramate makes no call to AWS, so it needs no credentials. What
			// the functions return is not needed to tell what the module reads.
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
			// Terramate cannot tell which file the module reads, so the file
			// that changed may be the one.
			name: "module that reads a file whose path cannot be determined",
			layout: []string{
				`f:a/terragrunt.hcl:` + undeterminedRead,
				`f:b/terragrunt.hcl:` + Block("terraform",
					Str("source", "github.com/some/repo"),
				).String(),
			},
			change: "data/123456789012.txt",
			want: RunExpected{
				Stdout: nljoin("a"),
				StderrRegexes: []string{
					`Warning: Terramate change detection cannot determine a file that a Terragrunt module reads\. Marking the module as changed`,
					regexp.QuoteMeta(`The Terragrunt module /a reads a file whose path is not known at /a/terragrunt.hcl:` +
						test.PosOf(t, undeterminedRead, "file(") + `: `),
					`Terramate does not call AWS for get_aws_account_id`,
				},
			},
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
			test.WriteFile(t, s.RootDir(), tc.change, "changed")
			s.Git().CommitAll("change a file")

			AssertRunResult(t, cli.Run("list", "--changed"), tc.want)
		})
	}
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
