// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/madlambda/spells/assert"
)

// Terragrunt 1.1.0 and later merge the autoinclude file, which moves the
// dependency to a known directory. Older versions ignore it, and their
// dependency cannot be determined.
func TestLoadKeepsTheUnresolvedDependenciesOfOtherVersions(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	write := func(path, content string) {
		path = filepath.Join(root, filepath.FromSlash(path))
		assert.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		assert.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	write("new/terragrunt.hcl", "terraform {\n  source = \"https://some.etc/prj\"\n}\n")
	write("app/terragrunt.hcl", `terraform {
  source = "https://some.etc/prj"
}

dependency "x" {
  config_path = "../${get_working_dir()}"
}
`)
	write("app/terragrunt.autoinclude.hcl", `dependency "x" {
  config_path = "../new"
}
`)

	facts, err := New().Load(filepath.Join(root, "app", "terragrunt.hcl"))
	assert.NoError(t, err)
	assert.IsTrue(t, facts.IsModule, "the configuration is a module")
	assert.EqualInts(t, 1, len(facts.Dependencies))
	assert.EqualStrings(t, filepath.Join(root, "new"), facts.Dependencies[0])
	assert.EqualInts(t, 0, len(facts.OtherDependencies))
	assert.EqualInts(t, 0, len(facts.UnresolvedDependencies))
	assert.EqualInts(t, 1, len(facts.OtherUnresolvedDependencies))
}

// Terragrunt 1.1.0 and later merge the autoinclude file, whose source
// cannot be determined. Older versions ignore it and load the module with
// the source of the configuration.
func TestLoadTakesTheSourceThatOlderVersionsDetermine(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	write := func(path, content string) {
		path = filepath.Join(root, filepath.FromSlash(path))
		assert.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		assert.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	write("app/terragrunt.hcl", "terraform {\n  source = \"https://some.etc/prj\"\n}\n")
	write("app/terragrunt.autoinclude.hcl", `terraform {
  source = "https://some.etc/${get_working_dir()}"
}
`)

	facts, err := New().Load(filepath.Join(root, "app", "terragrunt.hcl"))
	assert.NoError(t, err)
	assert.IsTrue(t, facts.IsModule, "the configuration is a module")
	assert.IsTrue(t, facts.UndeterminedSource == nil, "the source is undetermined: %+v", facts.UndeterminedSource)
	assert.EqualStrings(t, "https://some.etc/prj", facts.Source)
	assert.IsTrue(t, len(facts.Undetermined) > 0, "the versions disagree, so any change must change the module")
}
