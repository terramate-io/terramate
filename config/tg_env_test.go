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

// run.env is evaluated when the module looks up a variable that it sets, in
// any case on Windows.
func TestTerragruntModuleEvaluatesRunEnvForAVariableLookedUpInAnotherCaseOnWindows(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		goos     string
		wantEval bool
	}{
		{goos: "windows", wantEval: true},
		{goos: "linux", wantEval: false},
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
			evaluated := calls.Load() > 0
			assert.IsTrue(t, evaluated == tc.wantEval, "run.env evaluated: %t, want %t", evaluated, tc.wantEval)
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

// What the module does not read is not evaluated, so it cannot make the
// module fail.
func TestTerragruntModuleDoesNotEvaluateTheEnvThatItDoesNotRead(t *testing.T) {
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
