// Copyright 2023 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package stack_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/config"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/stack"
	"github.com/terramate-io/terramate/test"
	. "github.com/terramate-io/terramate/test/hclwrite/hclutils"
	"github.com/terramate-io/terramate/tf"
)

type repository struct {
	Dir     string
	modules []string
}

type listTestResult struct {
	list    []string
	changed []string
	err     error
}

type listTestcase struct {
	name        string
	baseRef     string
	repobuilder func(t *testing.T) repository
	want        listTestResult
}

const defaultBranch = "origin/main"

func TestListChangedStacks(t *testing.T) {
	t.Parallel()
	for _, tc := range []listTestcase{
		{
			name:        "single stack: not changed",
			repobuilder: singleNotChangedStack,
			want: listTestResult{
				list: []string{"/"},
			},
		},
		{
			name:        "single stack: not changed but with empty module source",
			repobuilder: singleNotChangedStackWithEmptyModuleSrc,
			want: listTestResult{
				list: []string{"/"},
			},
		},
		{
			name:        "single stack changed using different base",
			repobuilder: singleNotChangedStack,
			baseRef:     "HEAD^",
			want: listTestResult{
				list:    []string{"/"},
				changed: []string{"/"},
			},
		},
		{
			name:        "single stack: not changed on a new branch",
			repobuilder: singleNotChangedStackNewBranch,
			want: listTestResult{
				list: []string{"/"},
			},
		},
		{
			name:        "single stack: not merged commit branch",
			repobuilder: singleNotMergedCommitBranch,
			want: listTestResult{
				list:    []string{"/"},
				changed: []string{"/"},
			},
		},
		{
			name:        "single stack: changed",
			repobuilder: singleChangedStacksRepo,
			want: listTestResult{
				list:    []string{"/"},
				changed: []string{"/"},
			},
		},
		{
			name:        "single stack: dotfile changed",
			repobuilder: singleChangedDotFileStackRepo,
			want: listTestResult{
				list:    []string{"/"},
				changed: []string{"/"},
			},
		},
		{
			name:        "single stack: file inside dotdir changed",
			repobuilder: singleChangedDotDirStackRepo,
			want: listTestResult{
				list:    []string{"/"},
				changed: []string{"/"},
			},
		},
		{
			name:        "multiple stacks: one changed",
			repobuilder: multipleStacksOneChangedRepo,
			want: listTestResult{
				list:    []string{"/changed-stack", "/not-changed-stack"},
				changed: []string{"/changed-stack"},
			},
		},
		{
			name:        "multiple stacks: multiple changed",
			repobuilder: multipleChangedStacksRepo,
			want: listTestResult{
				list: []string{
					"/changed-stack",
					"/changed-stack-0",
					"/changed-stack-1",
					"/changed-stack-2",
					"/not-changed-stack",
				},
				changed: []string{
					"/changed-stack",
					"/changed-stack-0",
					"/changed-stack-1",
					"/changed-stack-2",
				},
			},
		},
		{
			name:        "single stack: single module changed",
			repobuilder: singleStackSingleModuleChangedRepo,
			want: listTestResult{
				list:    []string{"/stack"},
				changed: []string{"/stack"},
			},
		},
		{
			name:        "single stack: dependent module changed",
			repobuilder: singleStackDependentModuleChangedRepo,
			want: listTestResult{
				list:    []string{"/stack"},
				changed: []string{"/stack"},
			},
		},
		{
			name:        "single stack: dependent module changed has source path outside project root",
			repobuilder: singleStackDependentModuleChangedWithSourceOutsideRepo,
			want: listTestResult{
				list:    []string{"/stack"},
				changed: []string{},
			},
		},
		{
			name:        "multiple stack: single module changed",
			repobuilder: multipleStackOneChangedModule,
			want: listTestResult{
				list:    []string{"/stack1", "/stack2"},
				changed: []string{"/stack2"},
			},
		},
		{
			name:        "single Terragrunt stack with no changes",
			repobuilder: singleTerragruntStackWithNoChangesRepo,
			want: listTestResult{
				list: []string{"/tg-stack"},
			},
		},
		{
			// The autoinclude file is not read, but it is in the stack.
			name: "Terragrunt stack with an autoinclude file: the autoinclude file of the stack changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithAutoincludeFilesRepo(t, "tg-stack/terragrunt.autoinclude.hcl")
			},
			want: listTestResult{
				list:    []string{"/tg-stack"},
				changed: []string{"/tg-stack"},
			},
		},
		{
			name: "Terragrunt stack with an autoinclude file: the autoinclude file of an included file changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithAutoincludeFilesRepo(t, "inc/terragrunt.autoinclude.hcl")
			},
			want: listTestResult{
				list: []string{"/tg-stack"},
			},
		},
		{
			name: "Terragrunt stack with an autoinclude file: a file that an autoinclude file reads changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithAutoincludeFilesRepo(t, "inc/data.txt")
			},
			want: listTestResult{
				list: []string{"/tg-stack"},
			},
		},
		{
			name: "Terragrunt stack that reads the files of its own directory: another file changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStacksReadingDirectoriesRepo(t, `fileset(get_terragrunt_dir(), "*.yaml")`, `[]`, "other.txt", false)
			},
			want: listTestResult{
				list: []string{"/tg-stack-a", "/tg-stack-b"},
			},
		},
		{
			name: "Terragrunt stack that reads the files of a directory: a file in it changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStacksReadingDirectoriesRepo(t, `fileset("../data/sub", "*.yaml")`, `[]`, "sub/a.yaml", false)
			},
			want: listTestResult{
				list:    []string{"/tg-stack-a", "/tg-stack-b"},
				changed: []string{"/tg-stack-a"},
			},
		},
		{
			// Git keeps no empty directories, so the directory is gone, too.
			name: "Terragrunt stack that reads the files of a directory: the last file in it was deleted",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStacksReadingDirectoriesRepo(t, `fileset("../data/sub", "*.yaml")`, `[]`, "sub/a.yaml", true)
			},
			want: listTestResult{
				list:    []string{"/tg-stack-a", "/tg-stack-b"},
				changed: []string{"/tg-stack-a"},
			},
		},
		{
			name: "Terragrunt stack that checks for a file that does not exist: the file was created",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStacksReadingDirectoriesRepo(t, `fileexists("../data/new.txt")`, `[]`, "new.txt", false)
			},
			want: listTestResult{
				list:    []string{"/tg-stack-a", "/tg-stack-b"},
				changed: []string{"/tg-stack-a"},
			},
		},
		{
			// The pattern leads out of the path that fileset is given.
			name: "Terragrunt stack that reads the files of a directory with a pattern that leaves the path: a file in it changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStacksReadingDirectoriesRepo(t, `fileset(get_terragrunt_dir(), "../data/sub/*.yaml")`, `[]`, "sub/a.yaml", false)
			},
			want: listTestResult{
				list:    []string{"/tg-stack-a", "/tg-stack-b"},
				changed: []string{"/tg-stack-a"},
			},
		},
		{
			name: "Terragrunt stack that checks for a path below a file: another file changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStacksReadingDirectoriesRepo(t, `try(fileexists("${get_terragrunt_dir()}/terragrunt.hcl/x"), false)`, `[]`, "other.txt", false)
			},
			want: listTestResult{
				list: []string{"/tg-stack-a", "/tg-stack-b"},
			},
		},
		{
			name: "Terragrunt stacks that read the files of the directory of each other: another file changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStacksReadingDirectoriesRepo(t, `fileset("../tg-stack-b", "*.yaml")`, `fileset("../tg-stack-a", "*.yaml")`, "other.txt", false)
			},
			want: listTestResult{
				list: []string{"/tg-stack-a", "/tg-stack-b"},
			},
		},
		{
			// No file changed, so the file that the stack reads did not either.
			name: "Terragrunt stack that reads a file whose path is not known: no file changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithUndeterminedReadRepo(t, false)
			},
			want: listTestResult{
				list: []string{"/tg-stack"},
			},
		},
		{
			// The file whose path is not known is not tracked, as before
			// Terramate read Terragrunt configurations itself.
			name: "Terragrunt stack that reads a file whose path is not known: another file changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithUndeterminedReadRepo(t, true)
			},
			want: listTestResult{
				list: []string{"/tg-stack"},
			},
		},
		{
			name: "Terragrunt stack with var files: a required var file changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithVarFilesRepo(t, "required.tfvars", false)
			},
			want: listTestResult{
				list:    []string{"/tg-stack"},
				changed: []string{"/tg-stack"},
			},
		},
		{
			name: "Terragrunt stack with var files: an optional var file changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithVarFilesRepo(t, "optional.tfvars", false)
			},
			want: listTestResult{
				list:    []string{"/tg-stack"},
				changed: []string{"/tg-stack"},
			},
		},
		{
			name: "Terragrunt stack with var files: an optional var file was deleted",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithVarFilesRepo(t, "optional.tfvars", true)
			},
			want: listTestResult{
				list:    []string{"/tg-stack"},
				changed: []string{"/tg-stack"},
			},
		},
		{
			name: "Terragrunt stack with var files: an optional var file that did not exist was added",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithVarFilesRepo(t, "absent.tfvars", false)
			},
			want: listTestResult{
				list:    []string{"/tg-stack"},
				changed: []string{"/tg-stack"},
			},
		},
		{
			name: "Terragrunt stack with var files: a var file of a block for the destroy command changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithVarFilesRepo(t, "destroy.tfvars", false)
			},
			want: listTestResult{
				list:    []string{"/tg-stack"},
				changed: []string{"/tg-stack"},
			},
		},
		{
			name: "Terragrunt stack with var files: a var file of an included configuration changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithVarFilesRepo(t, "parent.tfvars", false)
			},
			want: listTestResult{
				list:    []string{"/tg-stack"},
				changed: []string{"/tg-stack"},
			},
		},
		{
			name: "Terragrunt stack with var files: a var file passed in the arguments changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithVarFilesRepo(t, "argument.tfvars", false)
			},
			want: listTestResult{
				list: []string{"/tg-stack"},
			},
		},
		{
			name: "Terragrunt stack with var files: another file changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return terragruntStackWithVarFilesRepo(t, "other.tfvars", false)
			},
			want: listTestResult{
				list: []string{"/tg-stack"},
			},
		},
		{
			name: "(terragrunt: auto): single Terragrunt stack with single local Terraform module changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return singleTerragruntStackWithSingleTerraformModuleChangedRepo(t, "auto")
			},
			want: listTestResult{
				list:    []string{"/tg-stack"},
				changed: []string{"/tg-stack"},
			},
		},
		{
			name: "(terragrunt: off): single Terragrunt stack with single local Terraform module changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return singleTerragruntStackWithSingleTerraformModuleChangedRepo(t, "off")
			},
			want: listTestResult{
				list:    []string{"/tg-stack"},
				changed: []string{},
			},
		},
		{
			name: "(terragrunt: force): single Terragrunt stack with single local Terraform module changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return singleTerragruntStackWithSingleTerraformModuleChangedRepo(t, "force")
			},
			want: listTestResult{
				list:    []string{"/tg-stack"},
				changed: []string{"/tg-stack"},
			},
		},
		{
			name: "opening files to read mark stack as changed",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return singleTerragruntStackWithDependentOnFileChangedRepo(t, "force")
			},
			want: listTestResult{
				list:    []string{"/stack1", "/stack2"},
				changed: []string{"/stack1"},
			},
		},
		{
			name: "opening file outside repo to read, ignores the file and give a warning",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return singleTerragruntStackWithDependentOnFileOutsideRepo(t, "force")
			},
			want: listTestResult{
				list:    []string{"/stack1", "/stack2"},
				changed: []string{},
			},
		},
		{
			name: "single Terragrunt stack with single local Terraform module changed referenced with abspath",
			repobuilder: func(t *testing.T) repository {
				t.Helper()
				return singleTerragruntStackWithSingleTerraformModuleChangedFromAbsPathSourceRepo(t, "force")
			},
			want: listTestResult{
				list:    []string{"/tg-stack"},
				changed: []string{"/tg-stack"},
			},
		},
		{
			name:        "Terragrunt stack changed due to referenced file changed",
			repobuilder: terragruntStackChangedDueToReferencedFileChangedRepo,
			want: listTestResult{
				list:    []string{"/tg-stack"},
				changed: []string{"/tg-stack"},
			},
		},
		// NOTE(i4k): The testcases below ensure dependant modules are not mark as changed when the dependency changes.
		// In the future, the dependencies will mark the dependant as changed if a flag is provided.
		{
			name:        "Terragrunt stack changed due to a dependency changed",
			repobuilder: terragruntStackChangedDueToDependencyChangedRepo,
			want: listTestResult{
				list:    []string{"/another-stack", "/tg-stack"},
				changed: []string{"/another-stack"},
			},
		},
		{
			name:        "Terragrunt stack changed due to the dep of a dep changed",
			repobuilder: terragruntStackChangedDueToDepOfDepStacksChangedRepo,
			want: listTestResult{
				list:    []string{"/dep-dep-tg-stack", "/dep-tg-stack", "/tg-stack"},
				changed: []string{"/dep-dep-tg-stack"},
			},
		},
		{
			name:        "Terragrunt stack changed due to the dep of a dep non-stack changed",
			repobuilder: terragruntStackChangedDueToDepOfDepNonStacksChangedRepo,
			want: listTestResult{
				list: []string{"/tg-stack"},
			},
		},
		{
			name:        "Terragrunt stack changed due to the dep of a dep local terraform changed",
			repobuilder: terragruntStackChangedDueToDepOfDepModuleSourceChangedRepo,
			want: listTestResult{
				list: []string{"/tg-stack"},
			},
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.baseRef == "" {
				tc.baseRef = defaultBranch
			}

			repo := tc.repobuilder(t)
			root, err := config.LoadRoot(repo.Dir, true)
			assert.NoError(t, err)
			g := test.NewGitWrapper(t, repo.Dir, []string{})
			m := stack.NewGitAwareManager(root, g)

			report, err := m.ListChanged(stack.ChangeConfig{
				BaseRef: tc.baseRef,
			})
			assert.EqualErrs(t, tc.want.err, err, "ListChanged() error")

			changedStacks := report.Stacks
			assertStacks(t, tc.want.changed, changedStacks, true)

			report, err = m.List(true)
			assert.EqualErrs(t, tc.want.err, err, "List() error")

			allstacks := report.Stacks
			assertStacks(t, tc.want.list, allstacks, false)
		})
	}
}

func TestListChangedStackReason(t *testing.T) {
	t.Parallel()
	repo := singleNotMergedCommitBranch(t)

	m := newManager(t, repo.Dir)
	report, err := m.ListChanged(stack.ChangeConfig{BaseRef: defaultBranch})
	assert.NoError(t, err, "unexpected error")

	changed := report.Stacks
	assert.EqualInts(t, 1, len(changed), "unexpected number of entries")
	assert.EqualStrings(t, "/", changed[0].Stack.Dir.String(), "stack dir mismatch")
	assert.EqualStrings(t, "stack has unmerged changes", changed[0].Reason)

	repo = singleStackDependentModuleChangedRepo(t)

	m = newManager(t, repo.Dir)
	report, err = m.ListChanged(stack.ChangeConfig{BaseRef: defaultBranch})
	assert.NoError(t, err, "unexpected error")

	changed = report.Stacks
	assert.EqualInts(t, 1, len(changed), "unexpected number of entries")
	assert.EqualStrings(t, "/stack", changed[0].Stack.Dir.String(), "stack dir mismatch")

	assert.IsTrue(t,
		strings.Contains(changed[0].Reason, "modules/module1") &&
			strings.Contains(changed[0].Reason, "../module2"),
		"unexpected reason %q (modules: %+v)", changed[0].Reason, repo.modules)
}

func assertStacks(
	t *testing.T, want []string, got []stack.Entry, wantReason bool,
) {
	t.Helper()
	assert.EqualInts(t, len(want), len(got), "wrong number of stacks: %+v", got)

	for i := 0; i < len(want); i++ {
		assert.EqualStrings(t, want[i], got[i].Stack.Dir.String(), "path mismatch")

		if wantReason {
			assert.IsTrue(t, got[i].Reason != "",
				"stack [%s] has no reason", got[i].Stack.Dir)
		}
	}
}

// singleChangedStacksRepo creates a new repository with the commands below:
//
// git init -b main <dir>
// cd <dir>
// terramate init
// git add terramate
// git commit -m "terramate message"
// git checkout -b testbranch
// echo foo > foo
// git add foo
// git commit -m "foo message"
// git checkout main
// git merge testbranch
// git checkout -b testbranch2
// echo bar > bar
// git add bar
// git commit -m "bar message"
func singleChangedStacksRepo(t *testing.T) repository {
	repo := singleMergeCommitRepo(t)

	g := test.NewGitWrapper(t, repo.Dir, []string{})

	assert.NoError(t, g.Checkout("testbranch2", true), "git checkout failed")

	_ = test.WriteFile(t, repo.Dir, "bar", "bar")

	assert.NoError(t, g.Add("bar"), "add bar failed")
	assert.NoError(t, g.Commit("bar message"), "bar commit failed")

	return repo
}

func singleChangedDotFileStackRepo(t *testing.T) repository {
	repo := singleMergeCommitRepo(t)

	g := test.NewGitWrapper(t, repo.Dir, []string{})

	assert.NoError(t, g.Checkout("testbranch2", true), "git checkout failed")

	_ = test.WriteFile(t, repo.Dir, ".bar", "bar")

	assert.NoError(t, g.Add(".bar"), "add .bar failed")
	assert.NoError(t, g.Commit("bar message"), "bar commit failed")
	return repo
}

func singleChangedDotDirStackRepo(t *testing.T) repository {
	repo := singleMergeCommitRepo(t)

	g := test.NewGitWrapper(t, repo.Dir, []string{})

	assert.NoError(t, g.Checkout("testbranch2", true), "git checkout failed")

	_ = test.WriteFile(t, filepath.Join(repo.Dir, ".bar"), "bar", "bar")

	assert.NoError(t, g.Add(".bar"), "add .bar dir failed")
	assert.NoError(t, g.Commit("bar dir message"), "bar commit failed")
	return repo
}

// singleNotChangedStack returns a committed stack in main.
func singleNotChangedStack(t *testing.T) repository {
	repo := test.NewRepo(t)

	g := test.NewGitWrapper(t, repo, []string{})

	root, err := config.LoadRoot(repo, false)
	assert.NoError(t, err)

	// make it a stack
	createStack(t, root, repo)
	assert.NoError(t, g.Add(stack.DefaultFilename), "add terramate file failed")
	assert.NoError(t, g.Commit("terramate message"), "terramate commit failed")

	// add a second commit to be able to test gitBaseRef=HEAD^
	readmePath := test.WriteFile(t, repo, "Something", "test")
	assert.NoError(t, g.Add(readmePath), "add terramate file failed")
	assert.NoError(t, g.Commit("add Something message"), "commit failed")

	assert.NoError(t, g.Push("origin", "main"), "push to origin")
	return repository{
		Dir: repo,
	}
}

func singleNotChangedStackWithEmptyModuleSrc(t *testing.T) repository {
	repo := singleNotChangedStack(t)
	g := test.NewGitWrapper(t, repo.Dir, []string{})
	test.WriteFile(t, repo.Dir, "main.tf", `
module "empty" {
	source = ""
}
`)

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")
	assert.NoError(t, g.Push("origin", "main"), "push to origin")
	return repo
}

// singleNotChangedStackNewBranch implements the behavior of returning "no
// changes" when the new branch revision matches the latest merge commit in
// main.
func singleNotChangedStackNewBranch(t *testing.T) repository {
	repo := singleNotChangedStack(t)

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch2", true), "git checkout failed")

	return repo
}

func addMergeCommit(t *testing.T, repodir, branch string) {
	g := test.NewGitWrapper(t, repodir, []string{})

	assert.NoError(t, g.Checkout("main", false), "checkout main failed")
	assert.NoError(t, g.Merge(branch), "git merge failed")
	assert.NoError(t, g.Push("origin", "main"), "git push origin main")
}

func singleNotMergedCommitBranch(t *testing.T) repository {
	repo := singleNotChangedStack(t)

	g := test.NewGitWrapper(t, repo.Dir, []string{})

	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	_ = test.WriteFile(t, repo.Dir, "foo", "foo")

	assert.NoError(t, g.Add("foo"), "add foo failed")
	assert.NoError(t, g.Commit("foo message"), "commit foo failed")

	return repo
}

func singleMergeCommitRepo(t *testing.T) repository {
	repo := singleNotChangedStack(t)

	g := test.NewGitWrapper(t, repo.Dir, []string{})

	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	_ = test.WriteFile(t, repo.Dir, "foo", "foo")

	assert.NoError(t, g.Add("foo"), "add foo failed")
	assert.NoError(t, g.Commit("foo message"), "commit foo failed")

	addMergeCommit(t, repo.Dir, "testbranch")

	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")
	return repo
}

func singleMergeCommitRepoNoStack(t *testing.T) repository {
	repodir := test.NewRepo(t)
	repo := repository{
		Dir: repodir,
	}

	g := test.NewGitWrapper(t, repo.Dir, []string{})

	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	_ = test.WriteFile(t, repo.Dir, "foo", "foo")

	assert.NoError(t, g.Add("foo"), "add foo failed")
	assert.NoError(t, g.Commit("foo message"), "commit foo failed")

	addMergeCommit(t, repo.Dir, "testbranch")

	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	return repo
}

func multipleStacksOneChangedRepo(t *testing.T) repository {
	repo := singleMergeCommitRepoNoStack(t)

	g := test.NewGitWrapper(t, repo.Dir, []string{})

	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	otherStack := filepath.Join(repo.Dir, "not-changed-stack")
	test.MkdirAll(t, otherStack)

	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, otherStack)

	assert.NoError(t, g.Add(filepath.Join(otherStack, stack.DefaultFilename)),
		"git add otherstack failed")
	assert.NoError(t, g.Commit("other stack message"), "commit failed")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete temp branch")

	// not merged changes
	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")

	otherStack = filepath.Join(repo.Dir, "changed-stack")
	test.MkdirAll(t, otherStack)

	root, err = config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, otherStack)

	assert.NoError(t, g.Add(filepath.Join(otherStack, stack.DefaultFilename)),
		"git add otherstack failed")
	assert.NoError(t, g.Commit("other stack message"), "commit failed")
	return repo
}

func multipleChangedStacksRepo(t *testing.T) repository {
	repo := multipleStacksOneChangedRepo(t)

	g := test.NewGitWrapper(t, repo.Dir, []string{})

	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)

	for i := 0; i < 3; i++ {
		otherStack := filepath.Join(repo.Dir, "changed-stack-"+fmt.Sprint(i))
		test.MkdirAll(t, otherStack)

		createStack(t, root, otherStack)
		assert.NoError(t, g.Add(filepath.Join(otherStack, stack.DefaultFilename)),
			"git add otherstack failed")
		assert.NoError(t, g.Commit("other stack message"), "commit failed")
	}

	return repo
}

func singleStackSingleModuleChangedRepo(t *testing.T) repository {
	repo := singleMergeCommitRepoNoStack(t)
	modules := test.Mkdir(t, repo.Dir, "modules")
	module1 := test.Mkdir(t, modules, "module1")
	module2 := test.Mkdir(t, modules, "module2")

	repo.modules = append(repo.modules, module1, module2)

	stack := test.Mkdir(t, repo.Dir, "stack")
	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)

	g := test.NewGitWrapper(t, repo.Dir, []string{})

	test.WriteFile(t, stack, "main.tf", `
module "something" {
	source = "../modules/module1"
}
`)

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	return repo
}

func multipleStackOneChangedModule(t *testing.T) repository {
	repo := singleMergeCommitRepoNoStack(t)

	g := test.NewGitWrapper(t, repo.Dir, []string{})

	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	otherStack := filepath.Join(repo.Dir, "stack1")
	test.MkdirAll(t, otherStack)

	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, otherStack)
	assert.NoError(t, g.Add(filepath.Join(otherStack, stack.DefaultFilename)),
		"git add otherstack failed")
	assert.NoError(t, g.Commit("other stack message"), "commit failed")

	otherStack = filepath.Join(repo.Dir, "stack2")
	test.MkdirAll(t, otherStack)

	assert.NoError(t, err)
	createStack(t, root, otherStack)
	assert.NoError(t, g.Add(filepath.Join(otherStack, stack.DefaultFilename)),
		"git add otherstack failed")
	assert.NoError(t, g.Commit("other stack message"), "commit failed")

	modules := test.Mkdir(t, repo.Dir, "modules")
	module := test.Mkdir(t, modules, "module1")

	mainFile := test.WriteFile(t, otherStack, "main.tf", `
module "something" {
	source = "../modules/module1"
}
`)

	assert.NoError(t, g.Add(mainFile), "add main.tf")
	assert.NoError(t, g.Commit("add main.tf"), "commit main.tf")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete temp branch")

	mainFile = test.WriteFile(t, module, "main.tf", "")
	assert.NoError(t, g.Add(mainFile))
	assert.NoError(t, g.Commit("test"))
	assert.NoError(t, g.Push("origin", "main"), "push origin main")

	assert.NoError(t, g.Checkout("testbranch", true))
	mainFile = test.WriteFile(t, module, "main.tf", "# comment")
	assert.NoError(t, g.Add(mainFile))
	assert.NoError(t, g.Commit("test"))

	return repo
}

func singleStackDependentModuleChangedRepo(t *testing.T) repository {
	repo := singleMergeCommitRepoNoStack(t)

	modules := test.Mkdir(t, repo.Dir, "modules")
	module1 := test.Mkdir(t, modules, "module1")
	module2 := test.Mkdir(t, modules, "module2")

	repo.modules = append(repo.modules, module1, module2)

	stack := test.Mkdir(t, repo.Dir, "stack")
	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)
	g := test.NewGitWrapper(t, repo.Dir, []string{})

	test.WriteFile(t, stack, "main.tf", `
module "something" {
	source = "../modules/module1"
}
`)

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	readmeFile := test.WriteFile(t, module2, "README.md", "GENERATED BY TERRAMATE TESTS!")
	assert.NoError(t, g.Add(readmeFile), "add readme file")
	assert.NoError(t, g.Commit("commit"), "commit readme")

	mainFile := test.WriteFile(t, module2, "main.tf", "")
	assert.NoError(t, g.Add(mainFile), "add main.tf")
	assert.NoError(t, g.Commit("commit main.tf"), "commit main.tf")

	mainFile = test.WriteFile(t, module1, "main.tf", `
module "module2" {
	source = "../module2"
}
`)

	assert.NoError(t, g.Add(mainFile), "add main.tf")
	assert.NoError(t, g.Commit("commit main.tf"), "commit main.tf")
	assert.NoError(t, g.Push("origin", "main"))

	assert.NoError(t, g.Checkout("change-module", true), "failed to create branch")
	mainFile = test.WriteFile(t, module2, "main.tf", `
# file changed
`)

	assert.NoError(t, g.Add(mainFile), "add main.tf")
	assert.NoError(t, g.Commit("commit main.tf"), "commit main.tf")

	return repo
}

func singleStackDependentModuleChangedWithSourceOutsideRepo(t *testing.T) repository {
	repo := singleMergeCommitRepoNoStack(t)

	modules := test.Mkdir(t, repo.Dir, "modules")
	module1 := test.Mkdir(t, modules, "module1")
	module2 := test.Mkdir(t, modules, "module2")

	repo.modules = append(repo.modules, module1, module2)

	stack := test.Mkdir(t, repo.Dir, "stack")
	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)
	g := test.NewGitWrapper(t, repo.Dir, []string{})

	test.WriteFile(t, stack, "main.tf", `
module "module1" {
	source = "../modules/module1"
}
`)
	test.WriteFile(t, module1, "main.tf", `
module "module2" {
	source = "../../../../../../../module2"
}
`)

	test.WriteFile(t, module2, "main.tf", `# nothing here`)

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")
	assert.NoError(t, g.Push("origin", "main"))

	assert.NoError(t, g.Checkout("change-module", true))

	test.WriteFile(t, module2, "main.tf", `
# any change
`)

	assert.NoError(t, g.Add(repo.Dir), "add main.tf")
	assert.NoError(t, g.Commit("commit module1/main.tf"), "commit main.tf")
	return repo
}

func singleTerragruntStackWithNoChangesRepo(t *testing.T) repository {
	repo := singleMergeCommitRepoNoStack(t)
	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Expr("experiments", `["terragrunt"]`),
			),
		),
	).String())
	modules := test.Mkdir(t, repo.Dir, "modules")
	module1 := test.Mkdir(t, modules, "module1")

	repo.modules = append(repo.modules, module1)

	stack := test.Mkdir(t, repo.Dir, "tg-stack")
	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	test.WriteFile(t, stack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "../modules/module1"),
		),
	).String())

	test.WriteFile(t, module1, "main.tf", `# empty file`)

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	// now we branch again and modify the module
	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")
	return repo
}

// undeterminedReadConfig is a Terragrunt configuration that reads a file whose
// path Terramate cannot determine.
const undeterminedReadConfig = `terraform {
  source = "https://some.etc/prj"
}

inputs = {
  doc = file("${get_working_dir()}.txt")
}
`

// terragruntStackWithUndeterminedReadRepo creates a repository with a
// Terragrunt stack that has no changes and reads a file whose path Terramate
// cannot determine. If changeFile is set, a file that no stack is known to
// use changes.
func terragruntStackWithUndeterminedReadRepo(t *testing.T, changeFile bool) repository {
	repo := singleMergeCommitRepoNoStack(t)
	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Expr("experiments", `["terragrunt"]`),
			),
		),
	).String())

	stack := test.Mkdir(t, repo.Dir, "tg-stack")
	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	test.WriteFile(t, stack, "terragrunt.hcl", undeterminedReadConfig)

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")
	if changeFile {
		test.WriteFile(t, repo.Dir, "data/123456789012.txt", `changed`)
		assert.NoError(t, g.Add(repo.Dir), "add files")
		assert.NoError(t, g.Commit("data changed"), "commit files")
	}
	return repo
}

// terragruntStackWithVarFilesRepo creates a repository with a Terragrunt
// stack that has no changes and passes the var files in the directory vars,
// which is no stack, in every way that Terragrunt has. The file change of
// vars changes: it is deleted if remove is set.
func terragruntStackWithVarFilesRepo(t *testing.T, change string, remove bool) repository {
	repo := singleMergeCommitRepoNoStack(t)
	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Expr("experiments", `["terragrunt"]`),
			),
		),
	).String())

	stack := test.Mkdir(t, repo.Dir, "tg-stack")
	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	test.WriteFile(t, repo.Dir, "root.hcl", `terraform {
  extra_arguments "parent" {
    commands           = ["plan"]
    required_var_files = ["${get_parent_terragrunt_dir()}/vars/parent.tfvars"]
  }
}
`)
	test.WriteFile(t, stack, "terragrunt.hcl", `include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["../vars/required.tfvars"]
    optional_var_files = ["${get_terragrunt_dir()}/../vars/optional.tfvars", "../vars/absent.tfvars"]
  }

  extra_arguments "destroy" {
    commands           = ["destroy"]
    required_var_files = ["../vars/destroy.tfvars"]
  }

  extra_arguments "args" {
    commands  = ["plan"]
    arguments = ["-var-file=../vars/argument.tfvars"]
  }
}
`)
	vars := test.Mkdir(t, repo.Dir, "vars")
	for _, name := range []string{"required", "optional", "destroy", "parent", "argument", "other"} {
		test.WriteFile(t, vars, name+".tfvars", `key = "value"`)
	}

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")
	if remove {
		test.RemoveAll(t, filepath.Join(vars, change))
	} else {
		test.WriteFile(t, vars, change, `key = "changed"`)
	}
	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("vars changed"), "commit files")
	return repo
}

// terragruntStacksReadingDirectoriesRepo creates a repository with two
// Terragrunt stacks that have no changes. The expressions filesA and filesB
// tell which files the stacks read. The directory data, which is no stack,
// holds the files other.txt and sub/a.yaml. The file change of it changes: it
// is deleted if remove is set.
func terragruntStacksReadingDirectoriesRepo(t *testing.T, filesA, filesB, change string, remove bool) repository {
	repo := singleMergeCommitRepoNoStack(t)
	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Expr("experiments", `["terragrunt"]`),
			),
		),
	).String())

	stackA := test.Mkdir(t, repo.Dir, "tg-stack-a")
	stackB := test.Mkdir(t, repo.Dir, "tg-stack-b")
	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stackA)
	createStack(t, root, stackB)

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	for dir, files := range map[string]string{stackA: filesA, stackB: filesB} {
		test.WriteFile(t, dir, "terragrunt.hcl", Doc(
			Block("terraform",
				Str("source", "https://some.etc/prj"),
			),
			Block("locals",
				Expr("files", files),
			),
		).String())
	}
	data := test.Mkdir(t, repo.Dir, "data")
	test.WriteFile(t, data, "other.txt", `content`)
	test.WriteFile(t, data, "sub/a.yaml", `content`)

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")
	if remove {
		// As in a fresh checkout, the directory of the file is gone with it.
		test.RemoveAll(t, filepath.Join(data, filepath.Dir(change)))
	} else {
		test.WriteFile(t, data, change, `changed`)
	}
	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("data changed"), "commit files")
	return repo
}

func singleTerragruntStackWithSingleTerraformModuleChangedRepo(t *testing.T, enabledOption string) repository {
	repo := singleMergeCommitRepoNoStack(t)
	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Block("change_detection",
					Block("terragrunt",
						Str("enabled", enabledOption),
					),
				),
			),
		),
	).String())
	modules := test.Mkdir(t, repo.Dir, "modules")
	module1 := test.Mkdir(t, modules, "module1")

	repo.modules = append(repo.modules, module1)

	stack := test.Mkdir(t, repo.Dir, "tg-stack")
	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	test.WriteFile(t, stack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "../modules/module1"),
		),
	).String())

	test.WriteFile(t, module1, "main.tf", `# empty file`)

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	// now we branch again and modify the module
	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")

	test.WriteFile(t, module1, "main.tf", `# changed file`)
	assert.NoError(t, g.Add(module1), "add files")
	assert.NoError(t, g.Commit("module changed"), "commit files")
	return repo
}

func singleTerragruntStackWithDependentOnFileChangedRepo(t *testing.T, enabledOption string) repository {
	repo := singleMergeCommitRepoNoStack(t)
	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Block("change_detection",
					Block("terragrunt",
						Str("enabled", enabledOption),
					),
				),
			),
		),
	).String())

	test.WriteFile(t, repo.Dir, "hello.txt", "good world")

	stack1 := test.Mkdir(t, repo.Dir, "stack1")
	stack2 := test.Mkdir(t, repo.Dir, "stack2")

	modules := test.Mkdir(t, repo.Dir, "modules")
	module1 := test.Mkdir(t, modules, "module1")

	repo.modules = append(repo.modules, module1)

	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)

	createStack(t, root, stack1)
	createStack(t, root, stack2)

	test.WriteFile(t, stack1, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "../modules/module1"),
		),
		Block("locals",
			Expr("hello", `file("../hello.txt")`),
		),
	).String())

	test.WriteFile(t, module1, "main.tf", `# empty file`)

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	// now we branch again and modify the hello.txt
	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")

	test.WriteFile(t, repo.Dir, "hello.txt", `evil world`)
	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("hello changed"), "commit files")
	return repo
}

func singleTerragruntStackWithDependentOnFileOutsideRepo(t *testing.T, enabledOption string) repository {
	repo := singleMergeCommitRepoNoStack(t)
	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Block("change_detection",
					Block("terragrunt",
						Str("enabled", enabledOption),
					),
				),
			),
		),
	).String())

	test.WriteFile(t, filepath.Dir(repo.Dir), "hello.txt", "good world")

	stack1 := test.Mkdir(t, repo.Dir, "stack1")
	stack2 := test.Mkdir(t, repo.Dir, "stack2")

	modules := test.Mkdir(t, repo.Dir, "modules")
	module1 := test.Mkdir(t, modules, "module1")

	repo.modules = append(repo.modules, module1)

	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)

	createStack(t, root, stack1)
	createStack(t, root, stack2)

	test.WriteFile(t, stack1, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "../modules/module1"),
		),
		Block("locals",
			Expr("hello", `file("../../hello.txt")`),
		),
	).String())

	test.WriteFile(t, module1, "main.tf", `# empty file`)

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	// now we branch again and modify the hello.txt
	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")

	test.WriteFile(t, filepath.Dir(repo.Dir), "hello.txt", `evil world`)
	test.WriteFile(t, repo.Dir, "bleh.txt", `anything just to have a commit`)
	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("hello changed"), "commit files")
	return repo
}

func singleTerragruntStackWithSingleTerraformModuleChangedFromAbsPathSourceRepo(t *testing.T, enabledOption string) repository {
	repo := singleMergeCommitRepoNoStack(t)
	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Block("change_detection",
					Block("terragrunt",
						Str("enabled", enabledOption),
					),
				),
			),
		),
	).String())
	modules := test.Mkdir(t, repo.Dir, "modules")
	module1 := test.Mkdir(t, modules, "module1")

	repo.modules = append(repo.modules, module1)

	stack := test.Mkdir(t, repo.Dir, "tg-stack")
	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	test.WriteFile(t, stack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "${get_repo_root()}/modules/module1"),
		),
	).String())

	test.WriteFile(t, module1, "main.tf", `# empty file`)

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	// now we branch again and modify the module
	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")

	test.WriteFile(t, module1, "main.tf", `# changed file`)
	assert.NoError(t, g.Add(module1), "add files")
	assert.NoError(t, g.Commit("module changed"), "commit files")
	return repo
}

func terragruntStackChangedDueToDependencyChangedRepo(t *testing.T) repository {
	repo := singleMergeCommitRepoNoStack(t)
	stack := test.Mkdir(t, repo.Dir, "tg-stack")
	anotherStack := test.Mkdir(t, repo.Dir, "another-stack")

	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)
	createStack(t, root, anotherStack)

	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Expr("experiments", `["terragrunt"]`),
			),
		),
	).String())

	test.WriteFile(t, stack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "github.com/test/test2"),
		),
		Block("dependency",
			Labels("another-stack"),
			Str("config_path", "../another-stack"),
		),
	).String())

	test.WriteFile(t, anotherStack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "https://etc/etc"),
		),
	).String())

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")
	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	// now we branch again and modify the dependency module
	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")
	test.WriteFile(t, anotherStack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "github.com/test/test3"),
		),
	).String())
	assert.NoError(t, g.Add(anotherStack), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	return repo
}

func terragruntStackChangedDueToDepOfDepStacksChangedRepo(t *testing.T) repository {
	repo := singleMergeCommitRepoNoStack(t)
	stack := test.Mkdir(t, repo.Dir, "tg-stack")
	depStack := test.Mkdir(t, repo.Dir, "dep-tg-stack")
	depDepStack := test.Mkdir(t, repo.Dir, "dep-dep-tg-stack")

	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)
	createStack(t, root, depStack)
	createStack(t, root, depDepStack)

	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Expr("experiments", `["terragrunt"]`),
			),
		),
	).String())

	test.WriteFile(t, stack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "github.com/test/test2"),
		),
		Block("dependency",
			Labels("dep-stack"),
			Str("config_path", "../dep-tg-stack"),
		),
	).String())

	test.WriteFile(t, depStack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "https://etc/etc"),
		),
		Block("dependency",
			Labels("dep-dep-stack"),
			Str("config_path", "../dep-dep-tg-stack"),
		),
	).String())

	test.WriteFile(t, depDepStack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "https://etc/etc"),
		),
	).String())

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")
	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	// now we branch again and modify the dep-dep-tg-stack module
	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")
	test.WriteFile(t, depDepStack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "changed/value"),
		),
	).String())
	assert.NoError(t, g.Add(depDepStack), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	return repo
}

func terragruntStackChangedDueToDepOfDepNonStacksChangedRepo(t *testing.T) repository {
	repo := singleMergeCommitRepoNoStack(t)
	stack := test.Mkdir(t, repo.Dir, "tg-stack")

	// note: below modules are not stacks
	depModule := test.Mkdir(t, repo.Dir, "dep-tg-module")
	depDepModule := test.Mkdir(t, repo.Dir, "dep-dep-tg-module")

	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)

	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Expr("experiments", `["terragrunt"]`),
			),
		),
	).String())

	test.WriteFile(t, stack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "github.com/test/test2"),
		),
		Block("dependency",
			Labels("dep-stack"),
			Str("config_path", "../dep-tg-module"),
		),
	).String())

	test.WriteFile(t, depModule, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "https://etc/etc"),
		),
		Block("dependency",
			Labels("dep-dep-stack"),
			Str("config_path", "../dep-dep-tg-module"),
		),
	).String())

	test.WriteFile(t, depDepModule, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "https://etc/etc"),
		),
	).String())

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")
	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	// now we branch again and modify the dep-dep-tg-stack module
	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")
	test.WriteFile(t, depDepModule, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "changed/value"),
		),
	).String())
	assert.NoError(t, g.Add(depDepModule), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	return repo
}

func terragruntStackChangedDueToDepOfDepModuleSourceChangedRepo(t *testing.T) repository {
	repo := singleMergeCommitRepoNoStack(t)
	stack := test.Mkdir(t, repo.Dir, "tg-stack")

	// note: below modules are not stacks
	depModule := test.Mkdir(t, repo.Dir, "dep-tg-module")
	depDepModule := test.Mkdir(t, repo.Dir, "dep-dep-tg-module")

	localModule := test.Mkdir(t, repo.Dir, "local-module")
	test.WriteFile(t, localModule, "main.tf", "# empty file")

	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)

	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Expr("experiments", `["terragrunt"]`),
			),
		),
	).String())

	test.WriteFile(t, stack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "github.com/test/test2"),
		),
		Block("dependency",
			Labels("dep-stack"),
			Str("config_path", "../dep-tg-module"),
		),
	).String())

	test.WriteFile(t, depModule, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "https://etc/etc"),
		),
		Block("dependency",
			Labels("dep-dep-stack"),
			Str("config_path", "../dep-dep-tg-module"),
		),
	).String())

	test.WriteFile(t, depDepModule, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "../local-module"),
		),
	).String())

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")
	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	// now we branch again and modify the dep-dep-tg-stack module
	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")
	test.WriteFile(t, localModule, "main.tf", "# changed file")
	assert.NoError(t, g.Add(localModule), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	return repo
}

func terragruntStackChangedDueToReferencedFileChangedRepo(t *testing.T) repository {
	repo := singleMergeCommitRepoNoStack(t)
	stack := test.Mkdir(t, repo.Dir, "tg-stack")

	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)

	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Expr("experiments", `["terragrunt"]`),
			),
		),
	).String())

	test.WriteFile(t, stack, "terragrunt.hcl", Doc(
		Block("terraform",
			Str("source", "github.com/test/test2"),
		),
		Block("include",
			Expr("path", `find_in_parent_folders()`),
		),
	).String())

	test.WriteFile(t, repo.Dir, "terragrunt.hcl", Doc(
		Block("terraform",
			Block("extra_arguments",
				Labels("common_vars"),
				Expr("commands", `get_terraform_commands_that_need_vars()`),
				Expr("required_var_files", `[find_in_parent_folders("common.tfvars")]`),
			),
		),
	).String())

	test.WriteFile(t, repo.Dir, "common.tfvars", `key = "value"`)

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")
	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	// now we branch again and modify the common.tfvars file
	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")
	test.WriteFile(t, repo.Dir, "common.tfvars", `key = "changed value"`)
	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	return repo
}

func newManager(t *testing.T, basedir string) *stack.Manager {
	root, err := config.LoadRoot(basedir, true)
	assert.NoError(t, err)
	g := test.NewGitWrapper(t, basedir, []string{})
	return stack.NewGitAwareManager(root, g)
}

func createStack(t *testing.T, root *config.Root, absdir string) {
	dir := project.PrjAbsPath(root.HostDir(), absdir)
	assert.NoError(t, stack.Create(root, config.Stack{Dir: dir}), "terramate init failed")
}

func TestTerragruntDependencyBlocksDoNotTriggerChangeDetection(t *testing.T) {
	t.Parallel()
	repo := terragruntNestedIncludesTransitiveDepsRepo(t)

	// First verify that the dependencies are correctly detected
	root, err := config.LoadRoot(repo.Dir, true)
	assert.NoError(t, err)

	fooTree, found := root.Lookup(project.NewPath("/foo"))
	assert.IsTrue(t, found, "foo stack not found")
	fooMod, err := fooTree.TerragruntModule()
	assert.NoError(t, err)
	t.Logf("foo module DependsOn: %v", fooMod.DependsOn)
	t.Logf("foo module After: %v", fooMod.After)

	m := newManager(t, repo.Dir)

	report, err := m.ListChanged(stack.ChangeConfig{BaseRef: defaultBranch})
	assert.NoError(t, err, "unexpected error")

	changed := report.Stacks

	// When base/eks/terragrunt.hcl changes:
	// - base/eks is NOT a stack (it's just an include file)
	// - /dev1/eks, /prod/eks, /preprod/eks are changed (they include base/eks/terragrunt.hcl)
	// - /foo is NOT changed (it only has dependency blocks pointing to the eks stacks,
	//   which are for output access, not for change detection)
	//
	// This test verifies that:
	// 1. Changes to included files propagate to the stacks that include them
	// 2. Dependency blocks do NOT trigger transitive change detection
	//
	// The /foo stack would only be marked as changed if:
	// - Its own terragrunt.hcl file changes
	// - The base/foo/instance.hcl file it includes changes
	// - Its local terraform module source changes
	expectedChanged := []string{
		"/dev1/eks",
		"/preprod/eks",
		"/prod/eks",
	}

	assertStacks(t, expectedChanged, changed, true)

	// Explicitly verify that /foo is NOT in the changed list
	for _, entry := range changed {
		assert.IsTrue(t, entry.Stack.Dir.String() != "/foo",
			"/foo should not be marked as changed when only its dependency targets change")
	}
}

func terragruntNestedIncludesTransitiveDepsRepo(t *testing.T) repository {
	repodir := test.NewRepo(t)
	repo := repository{
		Dir: repodir,
	}

	// Enable terragrunt change detection
	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Expr("experiments", `["terragrunt"]`),
			),
		),
	).String())

	// Create directories (create parent dirs first)
	test.Mkdir(t, repo.Dir, "base")
	baseEks := test.Mkdir(t, filepath.Join(repo.Dir, "base"), "eks")
	baseFoo := test.Mkdir(t, filepath.Join(repo.Dir, "base"), "foo")

	test.Mkdir(t, repo.Dir, "dev1")
	dev1Eks := test.Mkdir(t, filepath.Join(repo.Dir, "dev1"), "eks")

	test.Mkdir(t, repo.Dir, "prod")
	prodEks := test.Mkdir(t, filepath.Join(repo.Dir, "prod"), "eks")

	test.Mkdir(t, repo.Dir, "preprod")
	preprodEks := test.Mkdir(t, filepath.Join(repo.Dir, "preprod"), "eks")

	fooStack := test.Mkdir(t, repo.Dir, "foo")

	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)

	// Create stacks (only the runnable modules, NOT base/eks which is just an include file)
	createStack(t, root, dev1Eks)
	createStack(t, root, prodEks)
	createStack(t, root, preprodEks)
	createStack(t, root, fooStack)

	// base/eks/terragrunt.hcl - just a shared config file (not a runnable stack)
	// No terraform.source block, so it's not a runnable module
	test.WriteFile(t, baseEks, "terragrunt.hcl", Doc(
		Block("locals",
			Str("environment", "base"),
		),
	).String())

	// dev1/eks/terragrunt.hcl includes base/eks/terragrunt.hcl
	test.WriteFile(t, dev1Eks, "terragrunt.hcl", Doc(
		Block("include",
			Labels("base"),
			Expr("path", `find_in_parent_folders("base/eks/terragrunt.hcl")`),
		),
		Block("terraform",
			Str("source", "https://some.etc/eks"),
		),
	).String())

	// prod/eks/terragrunt.hcl includes base/eks/terragrunt.hcl
	test.WriteFile(t, prodEks, "terragrunt.hcl", Doc(
		Block("include",
			Labels("base"),
			Expr("path", `find_in_parent_folders("base/eks/terragrunt.hcl")`),
		),
		Block("terraform",
			Str("source", "https://some.etc/eks"),
		),
	).String())

	// preprod/eks/terragrunt.hcl includes base/eks/terragrunt.hcl
	test.WriteFile(t, preprodEks, "terragrunt.hcl", Doc(
		Block("include",
			Labels("base"),
			Expr("path", `find_in_parent_folders("base/eks/terragrunt.hcl")`),
		),
		Block("terraform",
			Str("source", "https://some.etc/eks"),
		),
	).String())

	// base/foo/instance.hcl is an include file (not runnable, no terraform block)
	// It has dependencies on the three eks stacks
	test.WriteFile(t, baseFoo, "instance.hcl", Doc(
		Block("dependency",
			Labels("dev1_eks"),
			Str("config_path", "../dev1/eks"),
		),
		Block("dependency",
			Labels("prod_eks"),
			Str("config_path", "../prod/eks"),
		),
		Block("dependency",
			Labels("preprod_eks"),
			Str("config_path", "../preprod/eks"),
		),
	).String())

	// foo/terragrunt.hcl includes base/foo/instance.hcl and is runnable
	test.WriteFile(t, fooStack, "terragrunt.hcl", Doc(
		Block("include",
			Labels("base"),
			Expr("path", `find_in_parent_folders("base/foo/instance.hcl")`),
		),
		Block("terraform",
			Str("source", "https://some.etc/instance"),
		),
	).String())

	// Setup git
	g := test.NewGitWrapper(t, repo.Dir, []string{})

	// Initial commit on testbranch
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")
	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("initial commit"), "commit files")

	// Merge into main
	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	// Now create a branch and modify base/eks/terragrunt.hcl
	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")
	test.WriteFile(t, baseEks, "terragrunt.hcl", Doc(
		Block("locals",
			Str("environment", "production"), // changed from "base"
			Str("region", "us-east-1"),       // added
		),
	).String())
	assert.NoError(t, g.Add(baseEks), "add files")
	assert.NoError(t, g.Commit("changed base/eks config"), "commit files")

	return repo
}

type changedStackWant struct {
	dir    string
	reason string
}

type localModulesTestcase struct {
	name string
	// base files are pushed to origin/main.
	base map[string]string
	// changes are committed on top of base in a new branch.
	changes map[string]string
	want    []changedStackWant
}

// localModulesRepo commits the base files to main, pushes them to
// origin/main and commits the changes on a new branch.
func localModulesRepo(t *testing.T, base, changes map[string]string) string {
	t.Helper()
	repodir := test.NewRepo(t)
	g := test.NewGitWrapper(t, repodir, []string{})

	for name, content := range base {
		test.WriteFile(t, repodir, name, content)
	}
	assert.NoError(t, g.Add(repodir), "add base files")
	assert.NoError(t, g.Commit("base files"), "commit base files")
	assert.NoError(t, g.Push("origin", "main"), "push origin main")

	assert.NoError(t, g.Checkout("change", true), "create change branch")
	for name, content := range changes {
		test.WriteFile(t, repodir, name, content)
	}
	assert.NoError(t, g.Add(repodir), "add changed files")
	assert.NoError(t, g.Commit("changes"), "commit changes")
	return repodir
}

func moduleCall(sources ...string) string {
	var b strings.Builder
	for i, src := range sources {
		fmt.Fprintf(&b, "module \"m%d\" {\n  source = %q\n}\n", i, src)
	}
	return b.String()
}

func assertChangedStacks(t *testing.T, want []changedStackWant, got []stack.Entry) {
	t.Helper()
	gotStrs := make([]string, len(got))
	for i, e := range got {
		gotStrs[i] = fmt.Sprintf("%s - %q", e.Stack.Dir, e.Reason)
	}
	wantStrs := make([]string, len(want))
	for i, w := range want {
		wantStrs[i] = fmt.Sprintf("%s - %q", w.dir, w.reason)
	}
	assert.EqualStrings(t, strings.Join(wantStrs, "\n"), strings.Join(gotStrs, "\n"))
}

// sharedModulesLayout has several Terraform and Terragrunt stacks calling the
// same local modules, so each module is reached many times in one ListChanged.
func sharedModulesLayout() map[string]string {
	return map[string]string{
		"terramate.tm.hcl": Doc(
			Block("terramate",
				Block("config",
					Block("change_detection",
						Block("terragrunt",
							Str("enabled", "force"),
						),
					),
				),
			),
		).String(),
		"modules/shared/main.tf":   moduleCall("../leaf"),
		"modules/shared/vars.tf":   `variable "a" {}`,
		"modules/leaf/main.tf":     "# leaf",
		"stacks/a/stack.tm.hcl":    "stack {}",
		"stacks/a/main.tf":         moduleCall("../../modules/shared"),
		"stacks/b/stack.tm.hcl":    "stack {}",
		"stacks/b/main.tf":         moduleCall("../../modules/shared"),
		"stacks/c/d/stack.tm.hcl":  "stack {}",
		"stacks/c/d/main.tf":       moduleCall("../../../modules/shared"),
		"stacks/e/stack.tm.hcl":    "stack {}",
		"stacks/e/main.tf":         moduleCall("../../modules/leaf"),
		"stacks/f/stack.tm.hcl":    "stack {}",
		"stacks/f/main.tf":         "# no module calls",
		"tg/a/stack.tm.hcl":        "stack {}",
		"tg/a/terragrunt.hcl":      Doc(Block("terraform", Str("source", "../../modules/shared"))).String(),
		"tg/b/stack.tm.hcl":        "stack {}",
		"tg/b/terragrunt.hcl":      Doc(Block("terraform", Str("source", "../../modules/shared"))).String(),
		"docs/README.md":           "# docs",
		"stacks/a/not-a-module.md": "# not a module",
	}
}

// twoPathsLayout has a module reached from the same root module through two
// different modules.
func twoPathsLayout() map[string]string {
	return map[string]string{
		"modules/top/main.tf":    moduleCall("../left", "../right"),
		"modules/left/main.tf":   moduleCall("../shared"),
		"modules/right/main.tf":  moduleCall("../shared"),
		"modules/shared/main.tf": "# shared",
		"s1/stack.tm.hcl":        "stack {}",
		"s1/main.tf":             moduleCall("../modules/top"),
		"s2/stack.tm.hcl":        "stack {}",
		"s2/main.tf":             moduleCall("../modules/right"),
		"s3/stack.tm.hcl":        "stack {}",
		"s3/main.tf":             moduleCall("../modules/shared"),
		"docs/README.md":         "# docs",
	}
}

// denseCycleLayout has n local modules, each calling all the others, and a
// stack calling the first. A guard that only stops cycles on the current
// call chain walks every simple path through them, which grows with n!.
func denseCycleLayout(n int) map[string]string {
	layout := map[string]string{
		"stack/stack.tm.hcl": "stack {}",
		"stack/main.tf":      moduleCall("../modules/m0"),
		"docs/README.md":     "# docs",
	}
	for i := 0; i < n; i++ {
		var sources []string
		for j := 0; j < n; j++ {
			if j != i {
				sources = append(sources, fmt.Sprintf("../m%d", j))
			}
		}
		layout[fmt.Sprintf("modules/m%d/main.tf", i)] = moduleCall(sources...)
	}
	return layout
}

// cycleLayout has local modules calling each other in a cycle: a -> b -> a.
func cycleLayout() map[string]string {
	return map[string]string{
		"modules/a/main.tf": moduleCall("../b", "../c"),
		"modules/b/main.tf": moduleCall("../a"),
		"modules/c/main.tf": "# c",
		"s1/stack.tm.hcl":   "stack {}",
		"s1/main.tf":        moduleCall("../modules/a"),
		"s2/stack.tm.hcl":   "stack {}",
		"s2/main.tf":        moduleCall("../modules/b"),
		"s3/stack.tm.hcl":   "stack {}",
		"s3/main.tf":        moduleCall("../modules/c"),
		"docs/README.md":    "# docs",
	}
}

func TestListChangedLocalModules(t *testing.T) {
	t.Parallel()

	for _, tc := range []localModulesTestcase{
		{
			// Both x and y call "../common", which resolves to a different
			// directory for each of them. Only y's common has changed.
			name: "same relative source from different modules",
			base: map[string]string{
				"modules/top/main.tf":      moduleCall("../a/x", "../b/y"),
				"modules/a/x/main.tf":      moduleCall("../common"),
				"modules/b/y/main.tf":      moduleCall("../common"),
				"modules/a/common/main.tf": "# a",
				"modules/b/common/main.tf": "# b",
				"stack/stack.tm.hcl":       "stack {}",
				"stack/main.tf":            moduleCall("../modules/top"),
			},
			changes: map[string]string{
				"modules/b/common/main.tf": "# b changed",
			},
			want: []changedStackWant{
				{
					dir: "/stack",
					reason: `stack changed because "../modules/top" changed because ` +
						`module "../modules/top" changed because ../modules/top changed because ` +
						`module "../b/y" changed because ../b/y changed because ` +
						`module "../common" has unmerged changes  `,
				},
			},
		},
		{
			name:    "shared module changed",
			base:    sharedModulesLayout(),
			changes: map[string]string{"modules/leaf/main.tf": "# leaf changed"},
			want: []changedStackWant{
				{
					dir: "/stacks/a",
					reason: `stack changed because "../../modules/shared" changed because ` +
						`module "../../modules/shared" changed because ../../modules/shared changed because ` +
						`module "../leaf" has unmerged changes `,
				},
				{
					dir: "/stacks/b",
					reason: `stack changed because "../../modules/shared" changed because ` +
						`module "../../modules/shared" changed because ../../modules/shared changed because ` +
						`module "../leaf" has unmerged changes `,
				},
				{
					dir: "/stacks/c/d",
					reason: `stack changed because "../../../modules/shared" changed because ` +
						`module "../../../modules/shared" changed because ../../../modules/shared changed because ` +
						`module "../leaf" has unmerged changes `,
				},
				{
					dir:    "/stacks/e",
					reason: `stack changed because "../../modules/leaf" changed because module "../../modules/leaf" has unmerged changes`,
				},
				{
					dir: "/tg/a",
					reason: `stack changed because module "/tg/a" changed because ` +
						`module "/tg/a" changed because ` +
						`module "../../modules/shared" changed because ../../modules/shared changed because ` +
						`module "../leaf" has unmerged changes `,
				},
				{
					dir: "/tg/b",
					reason: `stack changed because module "/tg/b" changed because ` +
						`module "/tg/b" changed because ` +
						`module "../../modules/shared" changed because ../../modules/shared changed because ` +
						`module "../leaf" has unmerged changes `,
				},
			},
		},
		{
			name:    "shared module unchanged",
			base:    sharedModulesLayout(),
			changes: map[string]string{"docs/README.md": "# docs changed"},
			want:    nil,
		},
		{
			name:    "shared module unchanged and one stack changed",
			base:    sharedModulesLayout(),
			changes: map[string]string{"stacks/f/main.tf": "# changed"},
			want: []changedStackWant{
				{dir: "/stacks/f", reason: "stack has unmerged changes"},
			},
		},
		{
			name:    "module reached through two paths changed",
			base:    twoPathsLayout(),
			changes: map[string]string{"modules/shared/main.tf": "# shared changed"},
			want: []changedStackWant{
				{
					dir: "/s1",
					reason: `stack changed because "../modules/top" changed because ` +
						`module "../modules/top" changed because ../modules/top changed because ` +
						`module "../left" changed because ../left changed because ` +
						`module "../shared" has unmerged changes  `,
				},
				{
					dir: "/s2",
					reason: `stack changed because "../modules/right" changed because ` +
						`module "../modules/right" changed because ../modules/right changed because ` +
						`module "../shared" has unmerged changes `,
				},
				{
					dir:    "/s3",
					reason: `stack changed because "../modules/shared" changed because module "../modules/shared" has unmerged changes`,
				},
			},
		},
		{
			name:    "second path of module reached through two paths changed",
			base:    twoPathsLayout(),
			changes: map[string]string{"modules/right/main.tf": moduleCall("../shared") + "# right changed"},
			want: []changedStackWant{
				{
					dir: "/s1",
					reason: `stack changed because "../modules/top" changed because ` +
						`module "../modules/top" changed because ../modules/top changed because ` +
						`module "../right" has unmerged changes `,
				},
				{
					dir:    "/s2",
					reason: `stack changed because "../modules/right" changed because module "../modules/right" has unmerged changes`,
				},
			},
		},
		{
			name:    "module reached through two paths unchanged",
			base:    twoPathsLayout(),
			changes: map[string]string{"docs/README.md": "# docs changed"},
			want:    nil,
		},
		{
			name:    "cycle between local modules unchanged",
			base:    cycleLayout(),
			changes: map[string]string{"docs/README.md": "# docs changed"},
			want:    nil,
		},
		{
			name:    "cycle between local modules changed inside the cycle",
			base:    cycleLayout(),
			changes: map[string]string{"modules/b/main.tf": moduleCall("../a") + "# b changed"},
			want: []changedStackWant{
				{
					dir: "/s1",
					reason: `stack changed because "../modules/a" changed because ` +
						`module "../modules/a" changed because ../modules/a changed because ` +
						`module "../b" has unmerged changes `,
				},
				{
					dir:    "/s2",
					reason: `stack changed because "../modules/b" changed because module "../modules/b" has unmerged changes`,
				},
			},
		},
		{
			// From s1 and s2 the change is only found after the cycle guard
			// has cut the call back to the module being checked.
			name:    "cycle between local modules changed after the cycle",
			base:    cycleLayout(),
			changes: map[string]string{"modules/c/main.tf": "# c changed"},
			want: []changedStackWant{
				{
					dir: "/s1",
					reason: `stack changed because "../modules/a" changed because ` +
						`module "../modules/a" changed because ../modules/a changed because ` +
						`module "../c" has unmerged changes `,
				},
				{
					dir: "/s2",
					reason: `stack changed because "../modules/b" changed because ` +
						`module "../modules/b" changed because ../modules/b changed because ` +
						`module "../a" changed because ../a changed because ` +
						`module "../c" has unmerged changes  `,
				},
				{
					dir:    "/s3",
					reason: `stack changed because "../modules/c" changed because module "../modules/c" has unmerged changes`,
				},
			},
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repodir := localModulesRepo(t, tc.base, tc.changes)
			m := newManager(t, repodir)
			report, err := m.ListChanged(stack.ChangeConfig{BaseRef: defaultBranch})
			assert.NoError(t, err)
			assertChangedStacks(t, tc.want, report.Stacks)
		})
	}
}

func TestListChangedParsesEachModuleOnce(t *testing.T) {
	// Not parallel: it replaces the package-level parse function.
	base := sharedModulesLayout()
	for name, content := range twoPathsLayout() {
		base["two/"+name] = content
	}
	// Modules in a cycle are never cached, so only one stack calls them.
	for name, content := range denseCycleLayout(6) {
		base["dense/"+name] = content
	}

	parsed := map[string]int{}
	restore := stack.SetParseModules(func(path string) ([]tf.Module, error) {
		parsed[path]++
		return tf.ParseModules(path)
	})
	defer restore()

	for _, changes := range []map[string]string{
		{"docs/README.md": "# docs changed"},
		{"modules/leaf/main.tf": "# leaf changed"},
		{"two/modules/shared/main.tf": "# shared changed"},
	} {
		repodir := localModulesRepo(t, base, changes)
		m := newManager(t, repodir)

		clear(parsed)

		_, err := m.ListChanged(stack.ChangeConfig{BaseRef: defaultBranch})
		assert.NoError(t, err)

		assert.IsTrue(t, len(parsed) > 0, "no files parsed")
		for path, count := range parsed {
			assert.IsTrue(t, count <= 1, "changes %v: %s parsed %d times", changes, path, count)
		}
	}
}

func TestListChangedLocalModuleSymlinkCycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink tests not supported on Windows")
	}
	t.Parallel()

	// modules/a/self is a symlink to modules/a, so the call to "./self"
	// reaches modules/a again through the path modules/a/self, then
	// modules/a/self/self, and so on.
	repodir := test.NewRepo(t)
	g := test.NewGitWrapper(t, repodir, []string{})

	test.WriteFile(t, repodir, "modules/.tmskip", "")
	test.WriteFile(t, repodir, "modules/a/main.tf", moduleCall("./self"))
	assert.NoError(t, os.Symlink(".", filepath.Join(repodir, "modules/a/self")))
	test.WriteFile(t, repodir, "stack/stack.tm.hcl", "stack {}")
	test.WriteFile(t, repodir, "stack/main.tf", moduleCall("../modules/a"))
	test.WriteFile(t, repodir, "docs/README.md", "# docs")
	assert.NoError(t, g.Add(repodir), "add base files")
	assert.NoError(t, g.Commit("base files"), "commit base files")
	assert.NoError(t, g.Push("origin", "main"), "push origin main")

	assert.NoError(t, g.Checkout("change", true), "create change branch")
	test.WriteFile(t, repodir, "docs/README.md", "# docs changed")
	assert.NoError(t, g.Add(repodir), "add changed files")
	assert.NoError(t, g.Commit("changes"), "commit changes")

	m := newManager(t, repodir)
	report, err := m.ListChanged(stack.ChangeConfig{BaseRef: defaultBranch})
	assert.NoError(t, err)
	assertChangedStacks(t, nil, report.Stacks)
}

func TestListChangedLocalModuleSymlinkAndTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink tests not supported on Windows")
	}
	t.Parallel()

	// modules/link is a symlink to modules/real. Git reports changes at the
	// real path only, so the module called through the link is unchanged
	// while the same module called by its real path is changed. Neither
	// result may be reused for the other.
	repodir := test.NewRepo(t)
	g := test.NewGitWrapper(t, repodir, []string{})

	test.WriteFile(t, repodir, "modules/.tmskip", "")
	test.WriteFile(t, repodir, "modules/real/main.tf", "# real")
	assert.NoError(t, os.Symlink("real", filepath.Join(repodir, "modules/link")))
	test.WriteFile(t, repodir, "a/stack.tm.hcl", "stack {}")
	test.WriteFile(t, repodir, "a/main.tf", moduleCall("../modules/link"))
	test.WriteFile(t, repodir, "b/stack.tm.hcl", "stack {}")
	test.WriteFile(t, repodir, "b/main.tf", moduleCall("../modules/real"))
	assert.NoError(t, g.Add(repodir), "add base files")
	assert.NoError(t, g.Commit("base files"), "commit base files")
	assert.NoError(t, g.Push("origin", "main"), "push origin main")

	assert.NoError(t, g.Checkout("change", true), "create change branch")
	test.WriteFile(t, repodir, "modules/real/main.tf", "# real changed")
	assert.NoError(t, g.Add(repodir), "add changed files")
	assert.NoError(t, g.Commit("changes"), "commit changes")

	m := newManager(t, repodir)
	report, err := m.ListChanged(stack.ChangeConfig{BaseRef: defaultBranch})
	assert.NoError(t, err)
	assertChangedStacks(t, []changedStackWant{
		{
			dir:    "/b",
			reason: `stack changed because "../modules/real" changed because module "../modules/real" has unmerged changes`,
		},
	}, report.Stacks)
}

func TestListChangedLocalModuleSymlinkAliases(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink tests not supported on Windows")
	}
	t.Parallel()

	// Each case reaches one module directory through two paths in a single
	// traversal. Nested sources are resolved against the path as written,
	// so each path can see different changes and both must be checked.
	for _, tc := range []struct {
		name string
		base map[string]string
		// links maps a symlink path to its target.
		links   map[string]string
		changes map[string]string
		want    []changedStackWant
	}{
		{
			// left/link and right/link both point to shared, whose "../leaf"
			// is left/leaf or right/leaf depending on the link.
			name: "sibling links to one module",
			base: map[string]string{
				"modules/.tmskip":            "",
				"modules/parent/main.tf":     moduleCall("../left/link", "../right/link"),
				"modules/shared/main.tf":     moduleCall("../leaf"),
				"modules/left/leaf/main.tf":  "# left leaf",
				"modules/right/leaf/main.tf": "# right leaf",
				"stack/stack.tm.hcl":         "stack {}",
				"stack/main.tf":              moduleCall("../modules/parent"),
			},
			links: map[string]string{
				"modules/left/link":  "../shared",
				"modules/right/link": "../shared",
			},
			changes: map[string]string{"modules/right/leaf/main.tf": "# right leaf changed"},
			want: []changedStackWant{
				{
					dir: "/stack",
					reason: `stack changed because "../modules/parent" changed because ` +
						`module "../modules/parent" changed because ../modules/parent changed because ` +
						`module "../right/link" changed because ../right/link changed because ` +
						`module "../leaf" has unmerged changes  `,
				},
			},
		},
		{
			// a/link points to real. From real "../leaf" is modules/leaf,
			// from a/link it is modules/a/leaf.
			name: "symlink checked before its target",
			base: map[string]string{
				"modules/.tmskip":        "",
				"modules/parent/main.tf": moduleCall("../a/link", "../real"),
				"modules/real/main.tf":   moduleCall("../leaf"),
				"modules/a/leaf/main.tf": "# a leaf",
				"modules/leaf/main.tf":   "# leaf",
				"stack/stack.tm.hcl":     "stack {}",
				"stack/main.tf":          moduleCall("../modules/parent"),
			},
			links:   map[string]string{"modules/a/link": "../real"},
			changes: map[string]string{"modules/leaf/main.tf": "# leaf changed"},
			want: []changedStackWant{
				{
					dir: "/stack",
					reason: `stack changed because "../modules/parent" changed because ` +
						`module "../modules/parent" changed because ../modules/parent changed because ` +
						`module "../real" changed because ../real changed because ` +
						`module "../leaf" has unmerged changes  `,
				},
			},
		},
		{
			name: "target checked before its symlink",
			base: map[string]string{
				"modules/.tmskip":        "",
				"modules/parent/main.tf": moduleCall("../real", "../a/link"),
				"modules/real/main.tf":   moduleCall("../leaf"),
				"modules/a/leaf/main.tf": "# a leaf",
				"modules/leaf/main.tf":   "# leaf",
				"stack/stack.tm.hcl":     "stack {}",
				"stack/main.tf":          moduleCall("../modules/parent"),
			},
			links:   map[string]string{"modules/a/link": "../real"},
			changes: map[string]string{"modules/a/leaf/main.tf": "# a leaf changed"},
			want: []changedStackWant{
				{
					dir: "/stack",
					reason: `stack changed because "../modules/parent" changed because ` +
						`module "../modules/parent" changed because ../modules/parent changed because ` +
						`module "../a/link" changed because ../a/link changed because ` +
						`module "../leaf" has unmerged changes  `,
				},
			},
		},
		{
			// a/link and b/link both point to shared. The walk through
			// a/link reaches m, whose call to b/link is cut because shared
			// is still being walked. top then calls m again, and the route
			// top -> m -> b/link -> b/leaf must still be walked.
			name: "alias cut short by another alias",
			base: map[string]string{
				"modules/.tmskip":        "",
				"modules/top/main.tf":    moduleCall("../a/link", "../m"),
				"modules/shared/main.tf": moduleCall("../../m", "../leaf"),
				"modules/m/main.tf":      moduleCall("../b/link"),
				"modules/a/leaf/main.tf": "# a leaf",
				"modules/b/leaf/main.tf": "# b leaf",
				"stack/stack.tm.hcl":     "stack {}",
				"stack/main.tf":          moduleCall("../modules/top"),
			},
			links: map[string]string{
				"modules/a/link": "../shared",
				"modules/b/link": "../shared",
			},
			changes: map[string]string{"modules/b/leaf/main.tf": "# b leaf changed"},
			want: []changedStackWant{
				{
					dir: "/stack",
					reason: `stack changed because "../modules/top" changed because ` +
						`module "../modules/top" changed because ../modules/top changed because ` +
						`module "../m" changed because ../m changed because ` +
						`module "../b/link" changed because ../b/link changed because ` +
						`module "../leaf" has unmerged changes   `,
				},
			},
		},
		{
			// As above, but y, called later by top, only reaches the cut
			// through the cycle x -> y -> x, so y's walk is cut short too.
			name: "cycle member cut short by another alias",
			base: map[string]string{
				"modules/.tmskip":        "",
				"modules/top/main.tf":    moduleCall("../a/link", "../y"),
				"modules/shared/main.tf": moduleCall("../../x", "../leaf"),
				"modules/x/main.tf":      moduleCall("../y", "../b/link"),
				"modules/y/main.tf":      moduleCall("../x"),
				"modules/a/leaf/main.tf": "# a leaf",
				"modules/b/leaf/main.tf": "# b leaf",
				"stack/stack.tm.hcl":     "stack {}",
				"stack/main.tf":          moduleCall("../modules/top"),
			},
			links: map[string]string{
				"modules/a/link": "../shared",
				"modules/b/link": "../shared",
			},
			changes: map[string]string{"modules/b/leaf/main.tf": "# b leaf changed"},
			want: []changedStackWant{
				{
					dir: "/stack",
					reason: `stack changed because "../modules/top" changed because ` +
						`module "../modules/top" changed because ../modules/top changed because ` +
						`module "../y" changed because ../y changed because ` +
						`module "../x" changed because ../x changed because ` +
						`module "../b/link" changed because ../b/link changed because ` +
						`module "../leaf" has unmerged changes    `,
				},
			},
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repodir := test.NewRepo(t)
			g := test.NewGitWrapper(t, repodir, []string{})

			for name, content := range tc.base {
				test.WriteFile(t, repodir, name, content)
			}
			for link, target := range tc.links {
				assert.NoError(t, os.Symlink(target, filepath.Join(repodir, link)))
			}
			assert.NoError(t, g.Add(repodir), "add base files")
			assert.NoError(t, g.Commit("base files"), "commit base files")
			assert.NoError(t, g.Push("origin", "main"), "push origin main")

			assert.NoError(t, g.Checkout("change", true), "create change branch")
			for name, content := range tc.changes {
				test.WriteFile(t, repodir, name, content)
			}
			assert.NoError(t, g.Add(repodir), "add changed files")
			assert.NoError(t, g.Commit("changes"), "commit changes")

			m := newManager(t, repodir)
			report, err := m.ListChanged(stack.ChangeConfig{BaseRef: defaultBranch})
			assert.NoError(t, err)
			assertChangedStacks(t, tc.want, report.Stacks)
		})
	}
}

// terragruntStackWithAutoincludeFilesRepo creates a repository with a
// Terragrunt stack that includes inc/root.hcl. The directories of the stack
// and of inc have autoinclude files, which Terramate does not read. The one
// of inc reads inc/data.txt. The file change changes.
func terragruntStackWithAutoincludeFilesRepo(t *testing.T, change string) repository {
	repo := singleMergeCommitRepoNoStack(t)
	test.WriteFile(t, repo.Dir, "terramate.tm.hcl", Doc(
		Block("terramate",
			Block("config",
				Expr("experiments", `["terragrunt"]`),
			),
		),
	).String())

	stack := test.Mkdir(t, repo.Dir, "tg-stack")
	root, err := config.LoadRoot(repo.Dir, false)
	assert.NoError(t, err)
	createStack(t, root, stack)

	g := test.NewGitWrapper(t, repo.Dir, []string{})
	assert.NoError(t, g.Checkout("testbranch", true), "create branch failed")

	test.WriteFile(t, stack, "terragrunt.hcl", `include "root" {
  path = "../inc/root.hcl"
}

terraform {
  source = "https://some.etc/prj"
}
`)
	test.WriteFile(t, stack, "terragrunt.autoinclude.hcl", `locals {
  x = "x"
}
`)
	test.WriteFile(t, repo.Dir, "inc/root.hcl", `locals {
  root = "root"
}
`)
	test.WriteFile(t, repo.Dir, "inc/terragrunt.autoinclude.hcl", `locals {
  data = file("data.txt")
}
`)
	test.WriteFile(t, repo.Dir, "inc/data.txt", `content`)

	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("files"), "commit files")

	addMergeCommit(t, repo.Dir, "testbranch")
	assert.NoError(t, g.DeleteBranch("testbranch"), "delete testbranch")

	assert.NoError(t, g.Checkout("testbranch2", true), "create branch testbranch2 failed")
	test.WriteFile(t, repo.Dir, change, `# changed`)
	assert.NoError(t, g.Add(repo.Dir), "add files")
	assert.NoError(t, g.Commit("autoinclude changed"), "commit files")
	return repo
}
