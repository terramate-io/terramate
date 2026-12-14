// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package config_test

import (
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/config"
	"github.com/terramate-io/terramate/stack"
	"github.com/terramate-io/terramate/test"
	"github.com/terramate-io/terramate/test/sandbox"
)

// Change detection loads and uses the Terragrunt modules only if
// terramate.config.change_detection.terragrunt.enabled enables it: auto if a
// stack has a Terragrunt configuration, force always, off never. They are
// loaded when a stack needs its module, so not if no stack has one.
func TestTerragruntModulesLoadedByChangeDetectionOption(t *testing.T) {
	t.Parallel()

	type testcase struct {
		name        string
		enabled     string
		tgStacks    bool
		wantLoaded  bool
		wantChanged []string
	}

	for _, tc := range []testcase{
		{
			name:        "auto with Terragrunt stacks",
			enabled:     "auto",
			tgStacks:    true,
			wantLoaded:  true,
			wantChanged: []string{"/a"},
		},
		{
			name:     "auto without Terragrunt stacks",
			enabled:  "auto",
			tgStacks: false,
		},
		{
			name:     "off with Terragrunt stacks",
			enabled:  "off",
			tgStacks: true,
		},
		{
			name:     "force without Terragrunt stacks",
			enabled:  "force",
			tgStacks: false,
		},
		{
			name:        "force with Terragrunt stacks",
			enabled:     "force",
			tgStacks:    true,
			wantLoaded:  true,
			wantChanged: []string{"/a"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.New(t)
			layout := []string{
				`f:terramate.tm.hcl:terramate {
  config {
    change_detection {
      terragrunt {
        enabled = "` + tc.enabled + `"
      }
    }
  }
}`,
				"s:a",
				"s:b",
				"f:mod/main.tf:# module",
				"f:other/main.tf:# module",
			}
			// The configurations are in the stacks, or in directories
			// that are not stacks.
			dirA, dirB := "a", "b"
			if !tc.tgStacks {
				dirA, dirB = "tg/a", "tg/b"
			}
			layout = append(layout,
				"f:"+dirA+`/terragrunt.hcl:terraform {
  source = "../mod"
}`,
				"f:"+dirB+`/terragrunt.hcl:dependency "a" {
  config_path = "../a"
}
terraform {
  source = "../other"
}`,
			)
			if !tc.tgStacks {
				layout = append(layout, "f:tg/mod/main.tf:# module", "f:tg/other/main.tf:# module")
			}
			s.BuildTree(layout)
			s.Git().CommitAll("create the stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			test.WriteFile(t, s.RootDir(), "mod/main.tf", "# changed")
			if !tc.tgStacks {
				test.WriteFile(t, s.RootDir(), "tg/mod/main.tf", "# changed")
			}
			s.Git().CommitAll("change the module")

			root, err := config.LoadRoot(s.RootDir(), false)
			assert.NoError(t, err)
			g := test.NewGitWrapper(t, s.RootDir(), []string{})
			m := stack.NewGitAwareManager(root, g)
			report, err := m.ListChanged(stack.ChangeConfig{BaseRef: "origin/main"})
			assert.NoError(t, err)

			var changed []string
			for _, e := range report.Stacks {
				changed = append(changed, e.Stack.Dir.String())
			}
			assert.EqualInts(t, len(tc.wantChanged), len(changed), "changed stacks: %v", changed)
			for i, want := range tc.wantChanged {
				assert.EqualStrings(t, want, changed[i])
			}
			assert.IsTrue(t, root.TerragruntModulesLoaded() == tc.wantLoaded,
				"Terragrunt modules loaded: got %t, want %t", root.TerragruntModulesLoaded(), tc.wantLoaded)
		})
	}
}
