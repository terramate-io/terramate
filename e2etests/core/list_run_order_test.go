// Copyright 2024 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package core_test

import (
	"path/filepath"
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

// TestRunOrderOfSelectedStacks checks that the order of the selected stacks
// respects every chain of constraints between them, also through stacks that
// are not selected, and that list and run use the same order.
//
// Stack names are chosen so that alphabetical order contradicts the expected
// order. Otherwise the tie-break of the order could hide a missing edge.
func TestRunOrderOfSelectedStacks(t *testing.T) {
	t.Parallel()

	type testcase struct {
		name    string
		layout  []string
		changed []string
		// want is the order of the changed stacks.
		want []string
		// wantAll is the order of all stacks, if checked.
		wantAll []string
	}

	for _, tc := range []testcase{
		{
			name: "nested stacks of a parent reached through the order of another stack",
			layout: []string{
				"s:parent",
				`s:parent/child:after=["/z-other"]`,
				"s:parent/child/nested/grandchild",
				"s:z-other",
			},
			changed: []string{"parent", "parent/child", "parent/child/nested/grandchild", "z-other"},
			want:    []string{"parent", "z-other", "parent/child", "parent/child/nested/grandchild"},
			wantAll: []string{"parent", "z-other", "parent/child", "parent/child/nested/grandchild"},
		},
		{
			name: "parent runs before a nested stack when the stack in between is not selected",
			layout: []string{
				`s:parent:after=["/z-other"]`,
				"s:parent/child",
				"s:parent/child/nested/grandchild",
				"s:z-other",
			},
			changed: []string{"parent", "parent/child/nested/grandchild", "z-other"},
			want:    []string{"z-other", "parent", "parent/child/nested/grandchild"},
		},
		{
			name: "chain through an unselected stack declared on the selected stacks",
			layout: []string{
				`s:z-a:before=["/m-b"]`,
				"s:m-b",
				`s:c-c:after=["/m-b"]`,
			},
			changed: []string{"z-a", "c-c"},
			want:    []string{"z-a", "c-c"},
		},
		{
			name: "chain through an unselected stack declared on each stack in turn",
			layout: []string{
				`s:z-a:before=["/m-b"]`,
				`s:m-b:before=["/c-c"]`,
				"s:c-c",
			},
			changed: []string{"z-a", "c-c"},
			want:    []string{"z-a", "c-c"},
		},
		{
			name: "chain through an unselected stack declared only on that stack",
			layout: []string{
				"s:z-a",
				`s:m-b:after=["/z-a"];before=["/c-c"]`,
				"s:c-c",
			},
			changed: []string{"z-a", "c-c"},
			want:    []string{"z-a", "c-c"},
			wantAll: []string{"z-a", "m-b", "c-c"},
		},
		{
			name: "order of an unselected nested stack with its parent selected",
			layout: []string{
				"s:parent",
				"s:parent/child",
				`s:parent/child/x:before=["/a-y"]`,
				"s:a-y",
			},
			changed: []string{"parent", "parent/child", "a-y"},
			want:    []string{"parent", "parent/child", "a-y"},
		},
		{
			name: "order of an unselected nested stack with the stack in between not selected",
			layout: []string{
				"s:parent",
				"s:parent/child",
				`s:parent/child/x:before=["/a-y"]`,
				"s:a-y",
			},
			changed: []string{"parent", "a-y"},
			want:    []string{"parent", "a-y"},
			wantAll: []string{"parent", "parent/child", "parent/child/x", "a-y"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := sandbox.New(t)
			s.BuildTree(tc.layout)
			s.Git().CommitAll("create stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			for _, dir := range tc.changed {
				s.RootEntry().CreateFile(dir+"/changed.txt", "changed")
			}
			s.Git().CommitAll("change stacks")

			cli := NewCLI(t, s.RootDir())
			assertRunOrder(t, cli, s.RootDir(), []string{"--changed"}, tc.want)
			if tc.wantAll != nil {
				assertRunOrder(t, cli, s.RootDir(), nil, tc.wantAll)
			}
		})
	}
}

// TestRunOrderCycleConnectedToSelectedStacks checks that a cycle among
// unselected stacks fails the order when it is connected to a selected stack,
// and is ignored when it is not.
func TestRunOrderCycleConnectedToSelectedStacks(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		"s:a",
		`s:b:before=["/a", "/c"]`,
		`s:c:before=["/b"]`,
		"s:unrelated",
	})
	s.Git().CommitAll("create stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("change")
	s.RootEntry().CreateFile("a/changed.txt", "changed")
	s.RootEntry().CreateFile("unrelated/changed.txt", "changed")
	s.Git().CommitAll("change stacks")

	cli := NewCLI(t, s.RootDir())
	wantCycle := RunExpected{
		Status:        defaultErrExitStatus,
		StderrRegexes: []string{"cycle detected"},
	}
	AssertRunResult(t, cli.Run("list", "--changed", "--run-order"), wantCycle)
	AssertRunResult(t, cli.Run("--quiet", "run", "-X", "--changed", "--", HelperPath, "stack-abs-path", s.RootDir()), wantCycle)

	unrelated := NewCLI(t, filepath.Join(s.RootDir(), "unrelated"))
	AssertRunResult(t, unrelated.Run("list", "--changed", "--run-order"), RunExpected{Stdout: ".\n"})
}

// TestRunOrderWarnsOnlyForConnectedStacks checks that an invalid order path
// is only reported for stacks connected to the selected stacks.
func TestRunOrderWarnsOnlyForConnectedStacks(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		"s:a",
		`s:b:after=["/a"]`,
		`s:b2:after=["/b", "/missing"]`,
		`s:unrelated:after=["/missing"]`,
	})
	s.Git().CommitAll("create stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("change")
	s.RootEntry().CreateFile("a/changed.txt", "changed")
	s.Git().CommitAll("change stacks")

	cli := NewCLI(t, s.RootDir())
	AssertRunResult(t, cli.Run("list", "--changed", "--run-order"), RunExpected{
		Stdout:          "a\n",
		StderrRegex:     `Stack /b2 references an invalid path \(/missing\)`,
		NoStderrRegexes: []string{`Stack /unrelated`},
	})
}

// TestRunOrderFailsOnInvalidTagOfConnectedStack checks that an invalid tag
// filter of a stack connected to the selected stacks fails the order, also
// when the stack is only connected through other entries of the same
// attribute.
func TestRunOrderFailsOnInvalidTagOfConnectedStack(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		"s:a",
		`s:b:after=["/a", "tag:_invalid"]`,
	})
	s.Git().CommitAll("create stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("change")
	s.RootEntry().CreateFile("a/changed.txt", "changed")
	s.Git().CommitAll("change stacks")

	cli := NewCLI(t, s.RootDir())
	want := RunExpected{
		Status:        defaultErrExitStatus,
		StderrRegexes: []string{`stack "/b"`, `invalid order entry "tag:_invalid"`},
	}
	AssertRunResult(t, cli.Run("list", "--changed", "--run-order"), want)
	AssertRunResult(t, cli.Run("--quiet", "run", "-X", "--changed", "--", HelperPath, "stack-abs-path", s.RootDir()), want)
}

// TestRunOrderOfNoSelectedStacks checks that ordering no stacks loads none,
// so a stack that fails to load does not fail a --changed run without
// changes, as without --run-order.
func TestRunOrderOfNoSelectedStacks(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		"s:a",
		`s:b:watch=["/b/dir"]`,
		"f:b/dir/file.txt:content",
	})
	s.Git().CommitAll("create stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("no-change")

	cli := NewCLI(t, s.RootDir())
	AssertRunResult(t, cli.Run("list", "--changed", "--run-order"), RunExpected{})
}

// assertRunOrder checks that list --run-order and run, without --parallel,
// both give the wanted order of stacks.
func assertRunOrder(t *testing.T, cli CLI, rootdir string, flags []string, want []string) {
	t.Helper()

	listArgs := append([]string{"list", "--run-order"}, flags...)
	AssertRunResult(t, cli.Run(listArgs...), RunExpected{Stdout: nljoin(want...)})

	absWant := make([]string, len(want))
	for i, dir := range want {
		absWant[i] = "/" + dir
	}
	runArgs := append(append([]string{"--quiet", "run", "-X"}, flags...), "--", HelperPath, "stack-abs-path", rootdir)
	AssertRunResult(t, cli.Run(runArgs...), RunExpected{Stdout: nljoin(absWant...)})
}
