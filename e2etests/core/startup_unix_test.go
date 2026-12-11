// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

//go:build unix

package core_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/madlambda/spells/assert"
	tm "github.com/terramate-io/terramate"
	. "github.com/terramate-io/terramate/e2etests/internal/runner"
	"github.com/terramate-io/terramate/test"
	. "github.com/terramate-io/terramate/test/hclwrite/hclutils"
	"github.com/terramate-io/terramate/test/sandbox"
)

// Regression test for https://github.com/terramate-io/terramate/issues/2401
func TestNoTerraformOpenTofuOrTerragruntBinaryIsRun(t *testing.T) {
	t.Parallel()

	type testcase struct {
		name   string
		layout []string

		// change is a file that changes after the stacks of the Terragrunt
		// modules were created and committed.
		change string

		args []string
		want RunExpected
	}

	for _, tc := range []testcase{
		{
			name: "at startup",
			args: []string{"version"},
			want: RunExpected{
				Stdout: tm.Version() + "\n",
			},
		},
		{
			name: "when scanning Terragrunt modules",
			layout: []string{
				`f:a/terragrunt.hcl:` + Doc(
					Block("terraform",
						Str("source", "github.com/some/repo"),
					),
					Block("dependency",
						Labels("b"),
						Str("config_path", "../b"),
					),
				).String(),
				`f:b/terragrunt.hcl:` + Block("terraform",
					Str("source", "github.com/some/repo"),
				).String(),
			},
			args: []string{"create", "--all-terragrunt"},
			want: RunExpected{
				Stdout: "Created stack /a\nCreated stack /b\n",
			},
		},
		{
			// Reading the outputs of the dependency would run the binary.
			name: "when a module reads a config that uses dependency outputs",
			layout: []string{
				`f:a/terragrunt.hcl:` + Doc(
					Block("terraform",
						Str("source", "github.com/some/repo"),
					),
					Block("locals",
						Expr("b", `read_terragrunt_config("../b/terragrunt.hcl")`),
					),
				).String(),
				`f:b/terragrunt.hcl:` + Doc(
					Block("terraform",
						Str("source", "github.com/some/repo"),
					),
					Block("dependency",
						Labels("c"),
						Str("config_path", "../c"),
						Expr("mock_outputs", `{ name = "mock" }`),
					),
					Expr("inputs", `{ name = dependency.c.outputs.name }`),
				).String(),
				`f:c/terragrunt.hcl:` + Block("terraform",
					Str("source", "github.com/some/repo"),
				).String(),
			},
			args: []string{"create", "--all-terragrunt"},
			want: RunExpected{
				Stdout: "Created stack /a\nCreated stack /b\nCreated stack /c\n",
			},
		},
		{
			name: "when detecting changed Terragrunt stacks",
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
						Expr("mock_outputs", `{ name = "mock" }`),
					),
					Expr("inputs", `{ name = dependency.b.outputs.name }`),
				).String(),
				`f:b/terragrunt.hcl:` + Block("terraform",
					Str("source", "github.com/some/repo"),
				).String(),
			},
			change: "shared.txt",
			args:   []string{"list", "--changed"},
			want: RunExpected{
				Stdout: "a\n",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree(tc.layout)

			// Each spy records its arguments, so running one leaves a trace.
			spyDir := test.TempDir(t)
			record := filepath.Join(test.TempDir(t), "invocations")
			for _, name := range []string{"tofu", "terraform", "terragrunt"} {
				test.WriteFile(t, spyDir, name, fmt.Sprintf("#!/bin/sh\necho \"%s $*\" >> '%s'\n", name, record))
			}

			cli := NewCLI(t, s.RootDir())
			cli.PrependToPath(spyDir)

			if tc.change != "" {
				AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
					IgnoreStdout: true,
				})
				s.Git().CommitAll("create the stacks")
				s.Git().Push("main")
				s.Git().CheckoutNew("change")
				test.WriteFile(t, s.RootDir(), tc.change, "changed")
				s.Git().CommitAll("change a file")
			}

			AssertRunResult(t, cli.Run(tc.args...), tc.want)

			invocations, err := os.ReadFile(record)
			assert.IsTrue(t, err != nil, "terramate %v ran: %s", tc.args, invocations)
			assert.IsTrue(t, os.IsNotExist(err), "reading the record of invocations: %v", err)
		})
	}
}
