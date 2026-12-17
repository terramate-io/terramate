// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package commands_test

import (
	"bytes"
	"context"
	"io"
	"regexp"
	"testing"
	"time"

	"github.com/madlambda/spells/assert"
	"github.com/rs/zerolog"

	"github.com/terramate-io/terramate/cloud/api/resources"
	cloudstack "github.com/terramate-io/terramate/cloud/api/stack"
	"github.com/terramate-io/terramate/commands"
	"github.com/terramate-io/terramate/commands/debug/show/generate_origins"
	"github.com/terramate-io/terramate/commands/debug/show/globals"
	"github.com/terramate-io/terramate/commands/debug/show/metadata"
	"github.com/terramate-io/terramate/commands/debug/show/runtime_env"
	scriptinfo "github.com/terramate-io/terramate/commands/script/info"
	"github.com/terramate-io/terramate/commands/trigger"
	"github.com/terramate-io/terramate/di"
	"github.com/terramate-io/terramate/engine"
	"github.com/terramate-io/terramate/generate"
	"github.com/terramate-io/terramate/generate/resolve"
	"github.com/terramate-io/terramate/printer"
	"github.com/terramate-io/terramate/test"
	"github.com/terramate-io/terramate/test/sandbox"
	"github.com/terramate-io/terramate/ui/tui/cliconfig"
)

func init() {
	zerolog.SetGlobalLevel(zerolog.Disabled)
}

type testCLI struct {
	workingDir string
	printers   printer.Printers
	engine     *engine.Engine
	stdout     *bytes.Buffer
}

func (c *testCLI) Version() string                  { return "test" }
func (c *testCLI) Product() string                  { return "terramate" }
func (c *testCLI) PrettyProduct() string            { return "Terramate" }
func (c *testCLI) WorkingDir() string               { return c.workingDir }
func (c *testCLI) Printers() printer.Printers       { return c.printers }
func (c *testCLI) Stdout() io.Writer                { return c.stdout }
func (c *testCLI) Stderr() io.Writer                { return io.Discard }
func (c *testCLI) Stdin() io.Reader                 { return bytes.NewBuffer(nil) }
func (c *testCLI) Config() cliconfig.Config         { return cliconfig.Config{} }
func (c *testCLI) Engine() *engine.Engine           { return c.engine }
func (c *testCLI) Reload(ctx context.Context) error { return c.engine.ReloadConfig(ctx) }

var _ commands.CLI = (*testCLI)(nil)

// The commands that select stacks with --changed select, in a project with
// Terragrunt stacks, the stacks that list --changed selects. They hung
// forever when they did not load the Terragrunt modules.
func TestChangedTerragruntStacksOfEveryCommand(t *testing.T) {
	t.Parallel()

	changed, err := engine.NewGitFilter(true, "", nil, nil)
	assert.NoError(t, err)
	stackHeader := regexp.MustCompile(`(?m)^stack "(/[^"]*)":$`)

	for _, tc := range []struct {
		name   string
		cmd    commands.Command
		stacks *regexp.Regexp
	}{
		{
			name:   "debug show metadata",
			cmd:    &metadata.Spec{GitFilter: changed},
			stacks: stackHeader,
		},
		{
			name:   "debug show globals",
			cmd:    &globals.Spec{GitFilter: changed},
			stacks: stackHeader,
		},
		{
			name:   "debug show runtime-env",
			cmd:    &runtimeenv.Spec{GitFilter: changed},
			stacks: stackHeader,
		},
		{
			name:   "debug show generate-origins",
			cmd:    &generateorigins.Spec{GitFilter: changed},
			stacks: regexp.MustCompile(`(?m)^(/[^ \n]*)/file\.txt origin:`),
		},
		{
			name:   "script info",
			cmd:    &scriptinfo.Spec{GitFilter: changed, Labels: []string{"info"}},
			stacks: regexp.MustCompile(`(?m)^  (/[^ \n]*)$`),
		},
		{
			name:   "trigger",
			cmd:    &trigger.FilterSpec{GitFilter: changed, Change: true},
			stacks: regexp.MustCompile(`(?m)^Created change trigger for stack "(/[^"]*)"$`),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.New(t)
			s.BuildTree([]string{
				`f:terramate.tm.hcl:terramate {
  config {
    experiments = ["scripts"]
  }
}
globals {
  g = 1
}
generate_file "file.txt" {
  content = "x"
}
script "info" {
  description = "info"
  job {
    command = ["echo"]
  }
}`,
				"s:a",
				"s:b",
				"s:plain",
				"f:mod/main.tf:# module",
				"f:other/main.tf:# module",
				`f:a/terragrunt.hcl:terraform {
  source = "../mod"
}`,
				`f:b/terragrunt.hcl:dependency "a" {
  config_path = "../a"
}
terraform {
  source = "../other"
}`,
			})
			s.Git().CommitAll("create the stacks")
			s.Git().Push("main")
			s.Git().CheckoutNew("change")
			test.WriteFile(t, s.RootDir(), "mod/main.tf", "# changed")
			s.Git().CommitAll("change the module of a")

			stdout := &bytes.Buffer{}
			printers := printer.Printers{
				Stdout: printer.NewPrinter(stdout),
				Stderr: printer.NewPrinter(io.Discard),
			}
			e, found, err := engine.Load(t.Context(), s.RootDir(), cliconfig.Config{}, engine.HumanMode, printers, 0)
			assert.NoError(t, err)
			assert.IsTrue(t, found, "project not found")

			// What list --changed selects.
			report, err := e.ListStacks(changed, cloudstack.AnyTarget, resources.NoStatusFilters(), false)
			assert.NoError(t, err)
			var want []string
			for _, entry := range report.Stacks {
				want = append(want, entry.Stack.Dir.String())
			}
			assert.EqualInts(t, 1, len(want), "list --changed: %v", want)
			assert.EqualStrings(t, "/a", want[0])

			// The command gets an engine that did not list the stacks yet.
			e, _, err = engine.Load(t.Context(), s.RootDir(), cliconfig.Config{}, engine.HumanMode, printers, 0)
			assert.NoError(t, err)

			b := di.NewBindings(context.Background())
			assert.NoError(t, di.Bind(b, resolve.NewAPI(t.TempDir())))
			assert.NoError(t, di.Bind(b, generate.NewAPI()))
			ctx := di.WithBindings(context.Background(), b)

			cli := &testCLI{workingDir: s.RootDir(), printers: printers, engine: e, stdout: stdout}
			done := make(chan error, 1)
			go func() { done <- tc.cmd.Exec(ctx, cli) }()
			var execErr error
			finished := false
			select {
			case execErr = <-done:
				finished = true
			case <-time.After(time.Minute):
			}
			assert.IsTrue(t, finished, "%s --changed hangs", tc.name)
			assert.NoError(t, execErr)

			var got []string
			for _, m := range tc.stacks.FindAllStringSubmatch(stdout.String(), -1) {
				got = append(got, m[1])
			}
			assert.EqualInts(t, len(want), len(got), "%s --changed: %v\n%s", tc.name, got, stdout.String())
			for i := range want {
				assert.EqualStrings(t, want[i], got[i])
			}
		})
	}
}
