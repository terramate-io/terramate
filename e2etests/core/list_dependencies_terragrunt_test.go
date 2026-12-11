// Copyright 2025 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package core_test

import (
	"path/filepath"
	"testing"

	. "github.com/terramate-io/terramate/e2etests/internal/runner"
	"github.com/terramate-io/terramate/test/hclwrite"
	. "github.com/terramate-io/terramate/test/hclwrite/hclutils"
	"github.com/terramate-io/terramate/test/sandbox"
)

func TestListTerragruntIncludeAllDependents(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		"f:terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		).String(),
		"f:stack-a/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("include",
				Labels("root"),
				Expr("path", `find_in_parent_folders()`),
			),
		).String(),
		"f:stack-b/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("include",
				Labels("root"),
				Expr("path", `find_in_parent_folders()`),
			),
			Block("dependency",
				Labels("stack_a"),
				Str("config_path", "../stack-a"),
			),
		).String(),
		"f:stack-c/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("include",
				Labels("root"),
				Expr("path", `find_in_parent_folders()`),
			),
			Block("dependency",
				Labels("stack_b"),
				Str("config_path", "../stack-b"),
			),
		).String(),
	})

	// Create Terramate stacks from Terragrunt modules
	cli := NewCLI(t, s.RootDir())
	AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
		IgnoreStdout: true,
	})

	s.Git().CommitAll("init stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("test-branch")

	// Change stack-a to select it
	s.RootEntry().CreateFile("stack-a/test.txt", "change")
	s.Git().Add("stack-a/test.txt")
	s.Git().Commit("change stack-a")

	// List changed stacks with all dependents
	res := cli.Run("list", "--changed", "--include-all-dependents")
	AssertRunResult(t, res, RunExpected{
		Stdout: nljoin("stack-a", "stack-b", "stack-c"),
	})
}

func TestListTerragruntOnlyAllDependents(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		"f:terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		).String(),
		"f:stack-a/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		).String(),
		"f:stack-b/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("dependency",
				Labels("stack_a"),
				Str("config_path", "../stack-a"),
			),
		).String(),
	})

	cli := NewCLI(t, s.RootDir())
	AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
		IgnoreStdout: true,
	})
	s.Git().CommitAll("init stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("test-branch")

	// Change stack-a
	s.RootEntry().CreateFile("stack-a/test.txt", "change")
	s.Git().Add("stack-a/test.txt")
	s.Git().Commit("change stack-a")

	// List only dependents of changed stacks (not including the changed stack itself)
	res := cli.Run("list", "--changed", "--only-all-dependents")
	AssertRunResult(t, res, RunExpected{
		Stdout: nljoin("stack-b"),
	})
}

func TestListTerragruntIncludeDependencies(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		"f:terragrunt.hcl:" + Doc(
			Block("terraform"),
		).String(),
		"f:stack-a/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		).String(),
		"f:stack-b/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("dependencies",
				Expr("paths", `["../stack-a"]`),
			),
		).String(),
		"f:stack-c/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("dependencies",
				Expr("paths", `["../stack-b"]`),
			),
		).String(),
	})

	cli := NewCLI(t, s.RootDir())
	AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
		IgnoreStdout: true,
	})
	s.Git().CommitAll("init stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("test-branch")

	// Change stack-c
	s.RootEntry().CreateFile("stack-c/test.txt", "change")
	s.Git().Add("stack-c/test.txt")
	s.Git().Commit("change stack-c")

	// List changed stacks with dependencies
	// After our fix, dependencies.paths should NOT widen scope, so we should only get stack-c
	res := cli.Run("list", "--changed", "--include-all-dependencies")
	AssertRunResult(t, res, RunExpected{
		Stdout:      nljoin("stack-c"),
		StderrRegex: "incomplete root module",
	})
}

func TestListTerragruntOnlyDependencies(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		"f:terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		).String(),
		"f:stack-a/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		).String(),
		"f:stack-b/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("dependencies",
				Expr("paths", `["../stack-a"]`),
			),
		).String(),
	})

	cli := NewCLI(t, s.RootDir())
	AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
		IgnoreStdout: true,
	})
	s.Git().CommitAll("init stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("test-branch")

	// Change stack-b
	s.RootEntry().CreateFile("stack-b/test.txt", "change")
	s.Git().Add("stack-b/test.txt")
	s.Git().Commit("change stack-b")

	// List only dependencies (not the changed stack itself)
	// After our fix, dependencies.paths should NOT widen scope, so we should get no stacks
	res := cli.Run("list", "--changed", "--only-all-dependencies")
	AssertRunResult(t, res, RunExpected{
		Stdout: "",
	})
}

func TestListTerragruntDependenciesPathsDoNotWidenScope(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		"f:terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		).String(),
		"f:stack-a/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		).String(),
		"f:stack-b/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("dependencies",
				Expr("paths", `["../stack-a"]`),
			),
		).String(),
		"f:stack-c/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("dependencies",
				Expr("paths", `["../stack-b"]`),
			),
		).String(),
	})

	cli := NewCLI(t, s.RootDir())
	AssertRunResult(t, cli.Run("create", "--all-terragrunt"), RunExpected{
		IgnoreStdout: true,
	})
	s.Git().CommitAll("init stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("test-branch")

	// Change stack-c
	s.RootEntry().CreateFile("stack-c/test.txt", "change")
	s.Git().Add("stack-c/test.txt")
	s.Git().Commit("change stack-c")

	// NEGATIVE TEST: dependencies.paths should NOT widen scope
	// With --include-all-dependencies, we should only get stack-c itself
	// because dependencies.paths is for ordering only, not data dependencies
	res := cli.Run("list", "--changed", "--include-all-dependencies")
	AssertRunResult(t, res, RunExpected{
		Stdout: nljoin("stack-c"),
	})
}

// A dependency that Terramate cannot determine leaves the stack out of change
// detection's concern, but a dependency filter that needs it fails. A path of
// dependencies.paths only orders the stacks, so the filters do not need it.
func TestListTerragruntDependencyFiltersWithUnknownDependencies(t *testing.T) {
	t.Parallel()

	const reason = "cannot determine dependency.unknown.config_path: " +
		"the working directory of Terragrunt is only known when Terragrunt runs"

	s := sandbox.New(t)
	s.BuildTree([]string{
		"s:stack-a",
		"s:stack-b",
		"s:stack-c",
		"f:stack-a/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		).String(),
		"f:stack-b/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("dependency",
				Labels("stack_a"),
				Str("config_path", "../stack-a"),
			),
			Block("dependencies",
				Expr("paths", `["../stack-${get_working_dir()}"]`),
			),
		).String(),
		"f:stack-c/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("dependency",
				Labels("unknown"),
				Expr("config_path", `"../stack-${get_working_dir()}"`),
			),
		).String(),
	})
	s.Git().CommitAll("init stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("test-branch")

	cli := NewCLI(t, s.RootDir())

	s.RootEntry().CreateFile("stack-b/test.txt", "change")
	s.Git().CommitAll("change stack-b")

	// The dependencies of stack-c are not needed, and the unknown path of
	// dependencies.paths of stack-b is no data dependency.
	AssertRunResult(t, cli.Run("list", "--changed", "--include-all-dependencies"), RunExpected{
		Stdout: nljoin("stack-a", "stack-b"),
	})

	// stack-c may depend on stack-b.
	AssertRunResult(t, cli.Run("list", "--changed", "--include-all-dependents"), RunExpected{
		Status:      1,
		StderrRegex: "dependencies of stack /stack-c: .*" + reason,
	})

	s.RootEntry().CreateFile("stack-c/test.txt", "change")
	s.Git().CommitAll("change stack-c")

	// Change detection does not need the dependencies.
	AssertRunResult(t, cli.Run("list", "--changed"), RunExpected{
		Stdout: nljoin("stack-b", "stack-c"),
	})

	AssertRunResult(t, cli.Run("list", "--changed", "--include-all-dependencies"), RunExpected{
		Status:      1,
		StderrRegex: "dependencies of stack /stack-c: .*" + reason,
	})
}

// A path of dependencies.paths that Terramate cannot determine only orders the
// stacks. The dependency filters do not need it.
func TestListTerragruntDependencyFiltersWithUnknownDependenciesPaths(t *testing.T) {
	t.Parallel()

	s := sandbox.New(t)
	s.BuildTree([]string{
		"s:stack-a",
		"s:stack-b",
		"s:stack-c",
		"f:stack-a/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		).String(),
		"f:stack-b/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("dependency",
				Labels("stack_a"),
				Str("config_path", "../stack-a"),
			),
			Block("dependencies",
				Expr("paths", `["../stack-${get_working_dir()}"]`),
			),
		).String(),
		"f:stack-c/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("dependency",
				Labels("stack_b"),
				Str("config_path", "../stack-b"),
			),
		).String(),
	})
	s.Git().CommitAll("init stacks")
	s.Git().Push("main")
	s.Git().CheckoutNew("test-branch")

	cli := NewCLI(t, s.RootDir())

	s.RootEntry().CreateFile("stack-b/test.txt", "change")
	s.Git().CommitAll("change stack-b")

	AssertRunResult(t, cli.Run("list", "--changed", "--include-all-dependencies"), RunExpected{
		Stdout: nljoin("stack-a", "stack-b"),
	})
	AssertRunResult(t, cli.Run("list", "--changed", "--include-all-dependents"), RunExpected{
		Stdout: nljoin("stack-b", "stack-c"),
	})
}

// Terragrunt 1.1.0 and later merge terragrunt.autoinclude.hcl, which moves
// the dependency of the consumer from stack old to stack new. Older versions
// ignore the file, so the consumer depends on stack old for them. The
// dependency filters take the dependencies of either version.
func TestListTerragruntDependencyFiltersTakeTheDependenciesOfEachVersion(t *testing.T) {
	t.Parallel()

	module := func(deps ...string) string {
		body := []hclwrite.BlockBuilder{
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		}
		for _, dep := range deps {
			body = append(body, Block("dependency",
				Labels("dep"),
				Str("config_path", dep),
			))
		}
		return Doc(body...).String()
	}

	s := sandbox.New(t)
	s.BuildTree([]string{
		"s:old",
		"s:new",
		"s:consumer",
		"f:old/terragrunt.hcl:" + module(),
		"f:new/terragrunt.hcl:" + module(),
		"f:consumer/terragrunt.hcl:" + module("../old"),
		"f:consumer/terragrunt.autoinclude.hcl:" + Doc(
			Block("dependency",
				Labels("dep"),
				Str("config_path", "../new"),
			),
		).String(),
	})
	s.Git().CommitAll("init stacks")
	s.Git().Push("main")

	cli := NewCLI(t, s.RootDir())

	s.Git().CheckoutNew("change-old")
	s.RootEntry().CreateFile("old/test.txt", "change")
	s.Git().CommitAll("change old")

	AssertRunResult(t, cli.Run("list", "--changed", "--include-all-dependents"), RunExpected{
		Stdout: nljoin("consumer", "old"),
	})
	AssertRunResult(t, cli.Run("list", "--changed", "--only-all-dependents"), RunExpected{
		Stdout: nljoin("consumer"),
	})

	s.RootEntry().CreateFile("consumer/test.txt", "change")
	s.Git().CommitAll("change consumer")

	// Stack old is a dependency of the consumer for the older versions,
	// which ignore the autoinclude file, and new for the newer ones. The
	// filters exclude the dependencies of every version, so old is
	// excluded as when Terramate read only the older versions.
	AssertRunResult(t, cli.Run("list", "--changed", "--exclude-all-dependencies"), RunExpected{
		Stdout: nljoin("consumer"),
	})
	AssertRunResult(t, cli.Run("list", "--changed", "--exclude-all-dependents"), RunExpected{
		Stdout: nljoin("old"),
	})

	s.RootEntry().CreateFile("new/test.txt", "change")
	s.Git().CommitAll("change new")

	AssertRunResult(t, cli.Run("list", "--changed", "--exclude-all-dependencies"), RunExpected{
		Stdout: nljoin("consumer"),
	})
	AssertRunResult(t, cli.Run("list", "--changed", "--exclude-all-dependents"), RunExpected{
		Stdout: nljoin("new", "old"),
	})

	s.Git().Checkout("main")
	s.Git().CheckoutNew("change-consumer")
	s.RootEntry().CreateFile("consumer/test.txt", "change")
	s.Git().CommitAll("change consumer")

	AssertRunResult(t, cli.Run("list", "--changed", "--include-all-dependencies"), RunExpected{
		Stdout: nljoin("consumer", "new", "old"),
	})
	AssertRunResult(t, cli.Run("list", "--changed", "--only-all-dependencies"), RunExpected{
		Stdout: nljoin("new", "old"),
	})
}

// Terragrunt 1.1.0 and later merge terragrunt.autoinclude.hcl, which moves
// the dependency of the consumer to stack new. For older versions, the
// dependency cannot be determined, so the consumer may depend on any stack.
func TestListTerragruntDependencyFiltersWithUnknownDependenciesOfOtherVersions(t *testing.T) {
	t.Parallel()

	const reason = "cannot determine dependency.dep.config_path: " +
		"the working directory of Terragrunt is only known when Terragrunt runs"

	s := sandbox.New(t)
	s.BuildTree([]string{
		"s:other",
		"s:new",
		"s:consumer",
		"f:other/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		).String(),
		"f:new/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
		).String(),
		"f:consumer/terragrunt.hcl:" + Doc(
			Block("terraform",
				Str("source", "github.com/example/module"),
			),
			Block("dependency",
				Labels("dep"),
				Expr("config_path", `"../${get_working_dir()}"`),
			),
		).String(),
		"f:consumer/terragrunt.autoinclude.hcl:" + Doc(
			Block("dependency",
				Labels("dep"),
				Str("config_path", "../new"),
			),
		).String(),
	})
	s.Git().CommitAll("init stacks")

	// Change detection marks the consumer as changed with any change, so
	// the stacks are selected by directory.
	cli := NewCLI(t, filepath.Join(s.RootDir(), "other"))

	// The consumer may depend on stack other.
	AssertRunResult(t, cli.Run("list", "--include-all-dependents"), RunExpected{
		Status:      1,
		StderrRegex: "dependencies of stack /consumer: .*" + reason,
	})
}
