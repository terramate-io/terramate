// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package stack_test

import (
	"strings"
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/stack"
)

// tgChangeDetectionConfig enables the change detection of Terragrunt modules.
const tgChangeDetectionConfig = `terramate {
  config {
    change_detection {
      terragrunt {
        enabled = "force"
      }
    }
  }
}
`

// tgModuleReading is the configuration of a Terragrunt module with a local
// source that has the given extra content.
func tgModuleReading(extra string) string {
	return `terraform {
  source = "../modules/m"
}
` + extra
}

// tgUndeterminedLayout has the stacks a and b, whose Terragrunt modules read
// the given files, the stack dep that a module can depend on, and the files
// shared/data.txt and docs/README.md, which no module needs to read.
func tgUndeterminedLayout(readsA, readsB string) map[string]string {
	return map[string]string{
		"terramate.tm.hcl":     tgChangeDetectionConfig,
		"modules/m/main.tf":    "# module",
		"shared/data.txt":      "data",
		"docs/README.md":       "# docs",
		"dep/stack.tm.hcl":     "stack {}",
		"dep/terragrunt.hcl":   tgModuleReading(""),
		"a/stack.tm.hcl":       "stack {}",
		"a/terragrunt.hcl":     tgModuleReading(readsA),
		"b/stack.tm.hcl":       "stack {}",
		"b/terragrunt.hcl":     tgModuleReading(readsB),
		"other/stack.tm.hcl":   "stack {}",
		"other/terragrunt.hcl": tgModuleReading(""),
	}
}

// A Terragrunt module that reads a file whose path cannot be determined fails
// change detection: whether the file changed is not known. A path that is
// known is tracked whether or not the file exists.
func TestListChangedTerragruntUndeterminedReads(t *testing.T) {
	t.Parallel()

	const (
		dependencyInInputs = `
dependency "d" {
  config_path = "../dep"
}

inputs = {
  data = file("../shared/${dependency.d.outputs.name}.txt")
}
`
		workingDirInLocals = `
locals {
  data = file("../shared/${get_working_dir()}.txt")
}
`
		// Terragrunt does not use the local, and the change is in the
		// folder of the glob.
		globInUnusedLocal = `
locals {
  files = mark_glob_as_read("../shared/*.txt")
}
`
		// Terramate ignores the call in inputs, as v0.17.4 did.
		globInInputs = `
inputs = {
  files = mark_glob_as_read("../shared/*.txt")
}
`
		missingFile = `
inputs = {
  data = file("../shared/missing.txt")
}
`
		// Terragrunt fails on an include whose file it does not find.
		missingInclude = `
include "root" {
  path = find_in_parent_folders("missing.hcl")
}
`
		// ignoreA is a trigger that ignores the changes of the stack a.
		ignoreA = `trigger {
  ctime   = 1797349290
  reason  = "ignored"
  type    = ignore-change
  context = stack
}
`
		// Terragrunt fails on a local that reads a file that does not
		// exist, unless the local catches the error.
		missingFileInLocals = `
locals {
  data = try(file("../shared/missing.txt"), "")
}
`
	)

	type testcase struct {
		name    string
		base    map[string]string
		changes map[string]string

		// wantErrs are the messages of the errors, one per error.
		wantErrs []string
		want     []changedStackWant
	}

	for _, tc := range []testcase{
		{
			name:    "dependency output in a read path of inputs",
			base:    tgUndeterminedLayout(dependencyInInputs, ""),
			changes: map[string]string{"docs/README.md": "# changed"},
			wantErrs: []string{
				undeterminedErr("/a/terragrunt.hcl:10,10-60", "/a", reasonDependency),
			},
		},
		{
			name:    "unsupported function in a read path of locals",
			base:    tgUndeterminedLayout(workingDirInLocals, ""),
			changes: map[string]string{"docs/README.md": "# changed"},
			wantErrs: []string{
				undeterminedErr("/a/terragrunt.hcl:6,10-52", "/a", reasonWorkingDir),
			},
		},
		{
			// The change of another stack does not hide the error.
			name:    "undetermined read path and another stack changed",
			base:    tgUndeterminedLayout(dependencyInInputs, ""),
			changes: map[string]string{"other/terragrunt.hcl": tgModuleReading("# changed")},
			wantErrs: []string{
				undeterminedErr("/a/terragrunt.hcl:10,10-60", "/a", reasonDependency),
			},
		},
		{
			// The errors of all stacks are reported together.
			name:    "undetermined read paths in two stacks",
			base:    tgUndeterminedLayout(dependencyInInputs, workingDirInLocals),
			changes: map[string]string{"docs/README.md": "# changed"},
			wantErrs: []string{
				undeterminedErr("/a/terragrunt.hcl:10,10-60", "/a", reasonDependency),
				undeterminedErr("/b/terragrunt.hcl:6,10-52", "/b", reasonWorkingDir),
			},
		},
		{
			// A stack whose changes are ignored is skipped before its
			// module is read.
			name: "undetermined read path in a stack whose changes are ignored",
			base: tgUndeterminedLayout(dependencyInInputs, ""),
			changes: map[string]string{
				"docs/README.md":              "# changed",
				".tmtriggers/a/ignore.tm.hcl": ignoreA,
			},
		},
		{
			name: "module that fails to load in a stack whose changes are ignored",
			base: tgUndeterminedLayout(missingInclude, ""),
			changes: map[string]string{
				"docs/README.md":              "# changed",
				".tmtriggers/a/ignore.tm.hcl": ignoreA,
			},
		},
		{
			// The other stacks of the changed module are detected.
			name: "changed module of a stack whose changes are ignored",
			base: tgUndeterminedLayout(dependencyInInputs, workingDirInLocals),
			changes: map[string]string{
				"modules/m/main.tf":           "# changed",
				".tmtriggers/a/ignore.tm.hcl": ignoreA,
				".tmtriggers/b/ignore.tm.hcl": ignoreA,
			},
			want: []changedStackWant{
				{
					dir:    "/dep",
					reason: `stack changed because module "/dep" changed because module "/dep" changed because module "../modules/m" has unmerged changes`,
				},
				{
					dir:    "/other",
					reason: `stack changed because module "/other" changed because module "/other" changed because module "../modules/m" has unmerged changes`,
				},
			},
		},
		{
			name:    "mark_glob_as_read in an unused local",
			base:    tgUndeterminedLayout(globInUnusedLocal, ""),
			changes: map[string]string{"shared/data.txt": "changed"},
			wantErrs: []string{
				undeterminedErr("/a/terragrunt.hcl:6,11-47", "/a", reasonGlob),
			},
		},
		{
			name:    "mark_glob_as_read in inputs",
			base:    tgUndeterminedLayout(globInInputs, ""),
			changes: map[string]string{"shared/data.txt": "changed"},
		},
		{
			name:    "known path of a file that does not exist",
			base:    tgUndeterminedLayout(missingFile, ""),
			changes: map[string]string{"docs/README.md": "# changed"},
		},
		{
			name:    "known path of a file that is added",
			base:    tgUndeterminedLayout(missingFile, ""),
			changes: map[string]string{"shared/missing.txt": "added"},
			want: []changedStackWant{
				{
					dir:    "/a",
					reason: `stack changed because module "/a" changed because module "/a" changed because "/shared/missing.txt" changed`,
				},
			},
		},
		{
			name:    "known path in locals of a file that does not exist",
			base:    tgUndeterminedLayout(missingFileInLocals, ""),
			changes: map[string]string{"docs/README.md": "# changed"},
		},
		{
			name:    "known path in locals of a file that is added",
			base:    tgUndeterminedLayout(missingFileInLocals, ""),
			changes: map[string]string{"shared/missing.txt": "added"},
			want: []changedStackWant{
				{
					dir:    "/a",
					reason: `stack changed because module "/a" changed because module "/a" changed because "/shared/missing.txt" changed`,
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repodir := localModulesRepo(t, tc.base, tc.changes)
			m := newManager(t, repodir)
			report, err := m.ListChanged(stack.ChangeConfig{BaseRef: defaultBranch})
			if len(tc.wantErrs) == 0 {
				assert.NoError(t, err)
				assertChangedStacks(t, tc.want, report.Stacks)
				return
			}
			assert.IsTrue(t, errors.IsKind(err, stack.ErrUndeterminedRead),
				"want an error of kind %q, got %v", stack.ErrUndeterminedRead, err)
			var list *errors.List
			assert.IsTrue(t, errors.As(err, &list), "want a list of errors, got %v", err)
			var got []string
			for _, e := range list.Errors() {
				got = append(got, e.Error())
			}
			assert.EqualStrings(t, strings.Join(tc.wantErrs, "\n"), strings.Join(got, "\n"))
		})
	}
}

// The reasons why a path cannot be determined.
var (
	reasonDependency = unsupportedRead("dependency.d.outputs")
	reasonWorkingDir = unsupportedRead("get_working_dir()")
	reasonGlob       = "mark_glob_as_read() is not yet supported in change detection. " +
		"If you need it, please open an issue at https://github.com/terramate-io/terramate/issues " +
		"explaining your use case."
)

// unsupportedRead returns the reason why the path of a read is not known
// that uses what change detection does not support yet.
func unsupportedRead(what string) string {
	return what + " is not yet supported in change detection " +
		"(used in the path of a file that the configuration reads). " +
		"If you need it, please open an issue at https://github.com/terramate-io/terramate/issues " +
		"explaining your use case."
}

// undeterminedErr returns the message of the error of a read path at the
// place pos of the module that cannot be determined.
func undeterminedErr(pos, module, reason string) string {
	return pos + ": listing changed stacks error: checking if Terragrunt module changes: " +
		"cannot determine the path of a file that a Terragrunt module reads: module " + module + ": " + reason
}
