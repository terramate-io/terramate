// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tui

import (
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/commands"
)

// Every command that can run Terragrunt change detection takes
// --terragrunt-feature, checks its values before anything is loaded, and
// loads the Terragrunt modules with them.
func TestTerragruntFeatureFlagOfEveryChangeDetectionCommand(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		cmd  []string
		args []string
	}{
		{cmd: []string{"list"}},
		{cmd: []string{"run"}, args: []string{"--", "echo"}},
		{cmd: []string{"script", "run"}, args: []string{"deploy"}},
		{cmd: []string{"script", "info"}, args: []string{"deploy"}},
		{cmd: []string{"debug", "show", "metadata"}},
		{cmd: []string{"debug", "show", "globals"}},
		{cmd: []string{"debug", "show", "generate-origins"}},
		{cmd: []string{"debug", "show", "runtime-env"}},
		{cmd: []string{"trigger"}, args: []string{"--status", "unhealthy"}},
		{cmd: []string{"experimental", "trigger"}, args: []string{"--status", "unhealthy"}},
	} {
		name := strings.Join(tc.cmd, " ")
		args := slices.Concat(tc.cmd, tc.args)
		withFlags := func(features ...string) []string {
			var flags []string
			for _, feature := range features {
				flags = append(flags, "--terragrunt-feature", feature)
			}
			return slices.Concat(tc.cmd, flags, tc.args)
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			features := []string{"a=1", "b=x,y", "a=2"}
			cmd, err := selectCommand(t, withFlags(features...))
			assert.NoError(t, err)
			req, ok := cmd.Requirements(t.Context(), nil).(*commands.EngineRequirement)
			assert.IsTrue(t, ok, "%s does not require the engine", name)
			assert.EqualStrings(t, strings.Join(features, "|"), strings.Join(req.TerragruntFeatures, "|"))

			cmd, err = selectCommand(t, args)
			assert.NoError(t, err)
			req = cmd.Requirements(t.Context(), nil).(*commands.EngineRequirement)
			assert.EqualInts(t, 0, len(req.TerragruntFeatures))

			for _, invalid := range []string{"a", "a=1=2"} {
				_, err := selectCommand(t, withFlags("b=1", invalid))
				assert.IsTrue(t, err != nil, "%s accepts --terragrunt-feature=%s", name, invalid)
			}
		})
	}
}

// trigger with the path of a stack does not run change detection, but a
// --terragrunt-feature that it is given must be valid all the same.
func TestTerragruntFeatureFlagOfTriggerByPath(t *testing.T) {
	t.Parallel()

	_, err := selectCommand(t, []string{"trigger", "--terragrunt-feature", "a=1", "/stack"})
	assert.NoError(t, err)
	_, err = selectCommand(t, []string{"trigger", "--terragrunt-feature", "a=1=2", "/stack"})
	assert.IsTrue(t, err != nil, "trigger accepts --terragrunt-feature=a=1=2")
}

// selectCommand parses the arguments as the CLI does and returns the
// command that they select.
func selectCommand(t *testing.T, args []string) (commands.Command, error) {
	t.Helper()
	c, err := NewCLI(WithStdout(io.Discard), WithStderr(io.Discard))
	assert.NoError(t, err)
	kctx, err := c.parser.Parse(args)
	assert.NoError(t, err, "parsing %v", args)
	return SelectCommand(t.Context(), c, kctx.Command(), c.input)
}
