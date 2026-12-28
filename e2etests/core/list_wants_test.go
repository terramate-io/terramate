// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package core_test

import (
	"path/filepath"
	"testing"

	. "github.com/terramate-io/terramate/e2etests/internal/runner"
	"github.com/terramate-io/terramate/test/sandbox"
)

func TestListChangedWhyOfWantedStacks(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		`s:a:wants=["/b"]`,
		"s:b",
		"s:c",
	})
	s.Git().CommitAll("create stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("change-a")
	s.RootEntry().CreateFile("a/main.tf", "# changed")
	s.Git().CommitAll("change a")

	cli := NewCLI(t, s.RootDir())
	AssertRunResult(t, cli.Run("list", "--changed", "--run-order", "--why"), RunExpected{
		Stdout: nljoin(
			"a - stack has unmerged changes",
			"b - stack is wanted by a selected stack",
		),
	})
}

func TestNoSelectedStacksLoadNoStacks(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		"s:a",
		// b fails to load: its watch entry is a directory.
		`s:b:watch=["/b/dir"]`,
		"f:b/dir/file.txt:content",
	})
	s.Git().CommitAll("create stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("no-change")

	cli := NewCLI(t, s.RootDir())
	AssertRunResult(t, cli.Run("list", "--changed", "--run-order"), RunExpected{})
	AssertRunResult(t, cli.Run("run", "-X", "--quiet", "--changed", "--", HelperPath, "stack-abs-path", s.RootDir()), RunExpected{})
}

func TestListAddsWantedStacksOnlyWithRunOrder(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		`s:m:wants=["/a"]`,
		`s:m/n:wants=["/b"]`,
		"s:a",
		"s:b",
	})

	cli := NewCLI(t, filepath.Join(s.RootDir(), "m"))
	AssertRunResult(t, cli.Run("list"), RunExpected{
		Stdout: nljoin(
			".",
			"n",
		),
	})
}
