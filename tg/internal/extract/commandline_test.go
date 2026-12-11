// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/madlambda/spells/assert"
)

func TestCommandLineSetsTheFunctionsOfTheCommandLine(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfgfile := filepath.Join(dir, "terragrunt.hcl")
	assert.NoError(t, os.WriteFile(cfgfile, []byte(`terraform {
  source = "../modules//${get_terraform_command()}-${join("-", get_terraform_cli_args())}-${get_terragrunt_source_cli_flag()}"
}
`), 0o600))

	for _, tc := range []struct {
		name        string
		commandLine *CommandLine
		want        string
	}{
		{
			name:        "empty command line",
			commandLine: &CommandLine{},
			want:        "../modules//--",
		},
		{
			name: "command line",
			commandLine: &CommandLine{
				Command:    "plan",
				Args:       []string{"-out", "plan.out"},
				SourceFlag: "src",
			},
			want: "../modules//plan--out-plan.out-src",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			facts, err := New().LoadWithEnv(cfgfile, Env{CommandLine: tc.commandLine})
			assert.NoError(t, err)
			assert.IsTrue(t, facts.IsModule, "want a module")
			assert.IsTrue(t, facts.UndeterminedSource == nil, "want a known source, got %+v", facts.UndeterminedSource)
			assert.EqualStrings(t, tc.want, facts.Source)
		})
	}

	t.Run("no command line", func(t *testing.T) {
		t.Parallel()

		facts, err := New().LoadWithEnv(cfgfile, Env{})
		assert.NoError(t, err)
		assert.IsTrue(t, facts.IsModule, "want a module")
		assert.IsTrue(t, facts.UndeterminedSource != nil, "want an unknown source, got %q", facts.Source)
	})
}
