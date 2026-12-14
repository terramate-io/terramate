// Copyright 2024 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package core_test

import (
	"testing"

	. "github.com/terramate-io/terramate/e2etests/internal/runner"
	"github.com/terramate-io/terramate/test/sandbox"
)

func TestListRunOrder(t *testing.T) {
	t.Parallel()

	type testcase struct {
		name   string
		layout []string
		want   RunExpected
	}

	for _, tcase := range []testcase{
		{
			name: "stack1 after stack2",
			layout: []string{
				`s:stack1:after=["/stack2"]`,
				"s:stack2",
			},
			want: RunExpected{
				Stdout: "stack2\nstack1\n",
			},
		},
		{
			name: "cycle between stack1 and stack2",
			layout: []string{
				`s:stack1:after=["/stack2"]`,
				`s:stack2:after=["/stack1"]`,
			},
			want: RunExpected{
				Status: 1,
				StderrRegexes: []string{
					"Invalid stack configuration",
					"cycle detected",
				},
			},
		},
	} {
		tc := tcase
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree(tc.layout)

			cli := NewCLI(t, s.RootDir())
			AssertRunResult(t, cli.Run("list", "--run-order"), tc.want)
		})
	}
}

// A parent stack runs before the stacks nested in it, also when it is
// reached through the order of another stack first. The parent here waits
// for another stack, so a nested stack that lost the order would run before
// it.
func TestRunOrderOfNestedStacksWithOrderedParent(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		"s:parent",
		`s:parent/child:after=["/z-other"]`,
		"s:parent/child/nested/grandchild",
		"s:z-other",
	})
	s.Git().CommitAll("create stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("change-all")
	for _, dir := range []string{"parent", "parent/child", "parent/child/nested/grandchild", "z-other"} {
		s.RootEntry().CreateFile(dir+"/changed.txt", "changed")
	}
	s.Git().CommitAll("change all stacks")

	cli := NewCLI(t, s.RootDir())
	want := RunExpected{Stdout: "parent\nz-other\nparent/child\nparent/child/nested/grandchild\n"}
	AssertRunResult(t, cli.Run("list", "--run-order"), want)
	AssertRunResult(t, cli.Run("list", "--changed", "--run-order"), want)

	wantRun := RunExpected{Stdout: nljoin("/parent", "/z-other", "/parent/child", "/parent/child/nested/grandchild")}
	AssertRunResult(t, cli.Run("--quiet", "run", "-X", "--", HelperPath, "stack-abs-path", s.RootDir()), wantRun)
	AssertRunResult(t, cli.Run("--quiet", "run", "-X", "--changed", "--", HelperPath, "stack-abs-path", s.RootDir()), wantRun)
}
