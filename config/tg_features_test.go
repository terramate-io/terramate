// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package config_test

import (
	"strings"
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/test/sandbox"
)

// featuresConfig is a Terragrunt configuration whose source and var file
// the feature flag env selects.
const featuresConfig = `feature "env" {
  default = "dev"
}

terraform {
  source = "github.com/some/repo//${feature.env.value}"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../vars/${feature.env.value}.tfvars"]
  }
}
`

// The feature flags of a stack are the ones of --terragrunt-feature if it is
// given, otherwise the ones of TG_FEATURE in the environment of the stack,
// otherwise the defaults. They select the source and the var files of the
// module.
//
// The test sets the environment of the process, so it does not run in
// parallel.
func TestTerragruntModuleTakesTheFeatureFlagsOfItsStack(t *testing.T) {
	for _, tc := range []struct {
		name       string
		processEnv string
		features   []string
		want       map[string]string
	}{
		{
			name: "defaults",
			want: map[string]string{
				"/process": "dev",
				"/runenv":  "qa",
				"/unset":   "dev",
			},
		},
		{
			name:       "TG_FEATURE of the process",
			processEnv: "env=prod",
			want: map[string]string{
				"/process": "prod",
				"/runenv":  "qa",
				"/unset":   "prod",
			},
		},
		{
			name:       "--terragrunt-feature",
			processEnv: "env=prod",
			features:   []string{"env=stage"},
			want: map[string]string{
				"/process": "stage",
				"/runenv":  "stage",
				"/unset":   "stage",
			},
		},
		{
			name:       "--terragrunt-feature for another flag",
			processEnv: "env=prod",
			features:   []string{"other=x"},
			want: map[string]string{
				"/process": "dev",
				"/runenv":  "dev",
				"/unset":   "dev",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TG_FEATURE", tc.processEnv)
			t.Setenv("TERRAGRUNT_FEATURE", "")

			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{
				"s:process",
				"f:process/terragrunt.hcl:" + featuresConfig,
				"s:runenv",
				"f:runenv/env.tm:" + runEnvConfig(`TG_FEATURE = "env=qa"`),
				"f:runenv/terragrunt.hcl:" + featuresConfig,
				"s:unset",
				"f:unset/env.tm:" + runEnvConfig(`TG_FEATURE = unset`),
				"f:unset/terragrunt.hcl:" + featuresConfig,
			})
			root := loadRootInRunEnv(t, s.RootDir(), tc.features...)
			for dir, env := range tc.want {
				tree, ok := root.Lookup(project.NewPath(dir))
				assert.IsTrue(t, ok, "stack %s not found", dir)
				mod, err := tree.TerragruntModule()
				assert.NoError(t, err)
				assert.IsTrue(t, mod != nil, "stack %s is not a module", dir)
				assert.EqualStrings(t, "github.com/some/repo//"+env, mod.Source, "source of %s", dir)
				assert.EqualStrings(t, "/vars/"+env+".tfvars", strings.Join(mod.DependsOn.Strings(), ","),
					"files that %s depends on", dir)
			}
		})
	}
}

// A feature flag without a default fails the module of the stack, as it
// fails Terragrunt, also when a value is given for it.
//
// The test sets the environment of the process, so it does not run in
// parallel.
func TestTerragruntModuleFailsOnAFeatureFlagWithoutDefault(t *testing.T) {
	t.Setenv("TG_FEATURE", "")
	t.Setenv("TERRAGRUNT_FEATURE", "")

	for _, features := range [][]string{nil, {"nodef=x"}} {
		s := sandbox.NoGit(t, true)
		s.BuildTree([]string{
			"s:stack",
			`f:stack/terragrunt.hcl:feature "nodef" {
}

terraform {
  source = "github.com/some/repo"
}
`,
		})
		root := loadRootInRunEnv(t, s.RootDir(), features...)
		tree, ok := root.Lookup(project.NewPath("/stack"))
		assert.IsTrue(t, ok, "stack not found")
		_, err := tree.TerragruntModule()
		assert.Error(t, err)
		for _, want := range []string{"stack/terragrunt.hcl:1", "the feature flag nodef has no default"} {
			assert.IsTrue(t, strings.Contains(err.Error(), want), "error %q does not tell %q", err, want)
		}
	}
}
