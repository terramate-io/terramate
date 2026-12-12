// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package config

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/project"
)

func TestEnvNameKeyFoldsCaseOnWindows(t *testing.T) {
	t.Parallel()

	assert.EqualStrings(t, "PATH", envNameKey("windows", "Path"))
	assert.EqualStrings(t, "Path", envNameKey("linux", "Path"))
	assert.EqualStrings(t, "Path", envNameKey("darwin", "Path"))
}

func TestRunEnvDiffersComparesNamesAsTheOS(t *testing.T) {
	t.Parallel()

	// The environment of Terramate, where names are compared as on Windows
	// by lookupEnv.
	lookupEnv := func(name string) (string, bool) {
		if envNameKey("windows", name) == "PATH" {
			return "/bin", true
		}
		return "", false
	}
	for _, tc := range []struct {
		name    string
		goos    string
		vars    map[string]string
		lookups []string
		all     bool
		want    bool
	}{
		{
			name:    "variable that the module looks up in another case, on Windows",
			goos:    "windows",
			vars:    map[string]string{"PATH": "/usr/bin"},
			lookups: []string{"Path"},
			want:    true,
		},
		{
			name:    "variable that the module looks up in another case, with the same value, on Windows",
			goos:    "windows",
			vars:    map[string]string{"PATH": "/bin"},
			lookups: []string{"Path"},
		},
		{
			name:    "variable of another name than the module looks up, on Linux",
			goos:    "linux",
			vars:    map[string]string{"PATH": "/usr/bin"},
			lookups: []string{"Path"},
		},
		{
			name: "any variable, for a module that runs commands",
			goos: "linux",
			vars: map[string]string{"PATH": "/usr/bin"},
			all:  true,
			want: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			lookups := envNameKeys(tc.goos, tc.lookups)
			got := runEnvDiffers(tc.goos, tc.vars, lookups, tc.all, lookupEnv)
			assert.IsTrue(t, got == tc.want, "runEnvDiffers() = %t, want %t", got, tc.want)
		})
	}
}

func TestTerragruntModuleLoadsInTheEnvOfAVariableLookedUpInAnotherCaseOnWindows(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		goos       string
		wantReload bool
	}{
		{goos: "windows", wantReload: true},
		{goos: "linux", wantReload: false},
	} {
		t.Run(tc.goos, func(t *testing.T) {
			t.Parallel()

			rootdir := t.TempDir()
			writeFile(t, rootdir, "terramate.tm", `terramate {
  config {
    run {
      env {
        TM_TEST_FOLD = "prod"
      }
    }
  }
}
`)
			writeFile(t, rootdir, "stack/stack.tm", "stack {}\n")
			// The module looks up the variable that run.env sets, in
			// another case.
			writeFile(t, rootdir, "stack/terragrunt.hcl", `terraform {
  source = "github.com/some/repo//${get_env("Tm_Test_Fold", "dev")}"
}
`)
			root, err := LoadRoot(rootdir, true)
			assert.NoError(t, err)
			root.goos = tc.goos

			var calls atomic.Int32
			root.SetTerragruntEnv(TerragruntEnv{
				Vars: func(*Stack) (map[string]string, error) {
					calls.Add(1)
					return map[string]string{"TM_TEST_FOLD": "prod"}, nil
				},
			})
			tree, ok := root.Lookup(project.NewPath("/stack"))
			assert.IsTrue(t, ok, "stack not found")
			mod, err := tree.TerragruntModule()
			assert.NoError(t, err)
			assert.IsTrue(t, mod != nil, "stack is not a module")
			reloaded := calls.Load() > 0
			assert.IsTrue(t, reloaded == tc.wantReload, "loaded in the env of the stack: %t, want %t", reloaded, tc.wantReload)
		})
	}
}

func writeFile(t *testing.T, rootdir, name, content string) {
	t.Helper()
	path := filepath.Join(rootdir, filepath.FromSlash(name))
	assert.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	assert.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func TestRunEnvSetsTheTerragruntConfigFileInAnyCaseOnWindows(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		goos string
		name string
		want bool
	}{
		{goos: "linux", name: "TG_CONFIG", want: true},
		{goos: "linux", name: "TERRAGRUNT_CONFIG", want: true},
		{goos: "linux", name: "tg_config", want: false},
		{goos: "darwin", name: "Tg_Config", want: false},
		{goos: "windows", name: "TG_CONFIG", want: true},
		{goos: "windows", name: "tg_config", want: true},
		{goos: "windows", name: "Terragrunt_Config", want: true},
		{goos: "windows", name: "TG_CONFIGS", want: false},
	} {
		got := setsTerragruntConfigFile(tc.goos, tc.name)
		assert.IsTrue(t, got == tc.want, "setsTerragruntConfigFile(%q, %q) = %t, want %t", tc.goos, tc.name, got, tc.want)
	}
}

// A module that loads in the environment of Terramate, but whose environment
// in its stack fails to load or makes it fail, is the module that loads in
// the environment of Terramate, as before Terramate read run.env.
func TestTerragruntModuleThatFailsOnlyInTheEnvOfItsStack(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		vars func(*Stack) (map[string]string, error)
	}{
		{
			name: "environment that fails to evaluate",
			vars: func(*Stack) (map[string]string, error) {
				return nil, errors.E("run.env fails to evaluate")
			},
		},
		{
			name: "module that fails to load in the environment",
			vars: func(*Stack) (map[string]string, error) {
				return map[string]string{"TM_TEST_TG_INCLUDE": "missing"}, nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rootdir := t.TempDir()
			writeFile(t, rootdir, "terramate.tm", `terramate {
  config {
    run {
      env {
        TM_TEST_TG_INCLUDE = "missing"
      }
    }
  }
}
`)
			writeFile(t, rootdir, "stack/stack.tm", "stack {}\n")
			writeFile(t, rootdir, "include/module.hcl", `terraform {
  source = "github.com/some/repo"
}
`)
			writeFile(t, rootdir, "stack/terragrunt.hcl", `include "env" {
  path = "${get_terragrunt_dir()}/../include/${get_env("TM_TEST_TG_INCLUDE", "module")}.hcl"
}
`)
			root, err := LoadRoot(rootdir, true)
			assert.NoError(t, err)
			root.SetTerragruntEnv(TerragruntEnv{Vars: tc.vars})

			tree, ok := root.Lookup(project.NewPath("/stack"))
			assert.IsTrue(t, ok, "stack not found")
			mod, err := tree.TerragruntModule()
			assert.NoError(t, err)
			assert.IsTrue(t, mod != nil, "want the module")
			assert.EqualStrings(t, "github.com/some/repo", mod.Source)
		})
	}
}

// A module that fails in the environment of Terramate and in the environment
// of its stack fails with the error of the environment of Terramate, as
// before Terramate read run.env.
func TestTerragruntModuleThatFailsInBothEnvsHasTheErrorOfTheEnvOfTerramate(t *testing.T) {
	t.Parallel()

	rootdir := t.TempDir()
	writeFile(t, rootdir, "terramate.tm", `terramate {
  config {
    run {
      env {
        TM_TEST_TG_INCLUDE = "missing"
      }
    }
  }
}
`)
	writeFile(t, rootdir, "stack/stack.tm", "stack {}\n")
	writeFile(t, rootdir, "stack/terragrunt.hcl", `include "env" {
  path = "${get_terragrunt_dir()}/../include/${get_env("TM_TEST_TG_INCLUDE", "alsomissing")}.hcl"
}
`)
	root, err := LoadRoot(rootdir, true)
	assert.NoError(t, err)
	root.SetTerragruntEnv(TerragruntEnv{Vars: func(*Stack) (map[string]string, error) {
		return map[string]string{"TM_TEST_TG_INCLUDE": "missing"}, nil
	}})

	tree, ok := root.Lookup(project.NewPath("/stack"))
	assert.IsTrue(t, ok, "stack not found")
	mod, err := tree.TerragruntModule()
	assert.IsTrue(t, err != nil, "want the load error")
	assert.IsTrue(t, strings.Contains(err.Error(), "alsomissing.hcl"), "want the error of the env of Terramate, got %v", err)
	assert.IsTrue(t, mod == nil, "want no module")
}

func TestTerragruntModuleThatFailsInTheEnvOfTerramateKeepsItsError(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		env  TerragruntEnv
	}{
		{
			name: "environment that fails to evaluate",
			env: TerragruntEnv{Vars: func(*Stack) (map[string]string, error) {
				return nil, errors.E("run.env fails to evaluate")
			}},
		},
		{
			name: "feature flags that fail to evaluate",
			env: TerragruntEnv{Features: func(*Stack) ([]string, error) {
				return nil, errors.E("feature flags fail to evaluate")
			}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rootdir := t.TempDir()
			writeFile(t, rootdir, "terramate.tm", `terramate {
  config {
    run {
      env {
        TM_TEST_TG_VAR = "value"
      }
    }
  }
}
`)
			writeFile(t, rootdir, "stack/stack.tm", "stack {}\n")
			writeFile(t, rootdir, "stack/terragrunt.hcl", `terraform {
  source = file("missing.txt")
}
`)
			root, err := LoadRoot(rootdir, true)
			assert.NoError(t, err)
			root.SetTerragruntEnv(tc.env)

			tree, ok := root.Lookup(project.NewPath("/stack"))
			assert.IsTrue(t, ok, "stack not found")
			mod, err := tree.TerragruntModule()
			assert.IsTrue(t, err != nil, "want the load error")
			assert.IsTrue(t, strings.Contains(err.Error(), "missing.txt"), "want the load error, got %v", err)
			assert.IsTrue(t, mod == nil, "want no module")
		})
	}
}
