// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package core_test

import (
	"strings"
	"testing"

	"github.com/madlambda/spells/assert"

	. "github.com/terramate-io/terramate/e2etests/internal/runner"
	"github.com/terramate-io/terramate/test/sandbox"
)

func TestGenerateWarnsOnceAboutUnplacedAnnotations(t *testing.T) {
	t.Parallel()

	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		"s:stacks/a",
		"s:stacks/b",
		`f:terramate.tm:terramate {
  config {
    generate {
      hcl_linter_annotations = true
    }
  }
}
`,
		`f:stacks/gen.tm:generate_hcl "main.tf" {
  content {
    # tflint-ignore: placed
    a = tm_merge({
      # tflint-ignore: unplaced
      b = 1
    })
  }
}
`,
	})

	const warning = "linter annotation is not part of the generated code: # tflint-ignore: unplaced"

	tmcli := NewCLI(t, s.RootDir())
	res := tmcli.Run("generate")
	AssertRunResult(t, res, RunExpected{
		StdoutRegex: "Code generation report",
		StderrRegex: "/stacks/gen.tm:5,7-.*" + warning,
	})
	assert.EqualInts(t, 1, strings.Count(res.Stderr, warning), "stderr: %s", res.Stderr)

	for _, stack := range []string{"a", "b"} {
		got := string(s.RootEntry().ReadFile("stacks/" + stack + "/main.tf"))
		assert.IsTrue(t, strings.Contains(got, "# tflint-ignore: placed\na = {\n  b = 1\n}\n"), "generated code: %s", got)
	}

	// The detection of outdated code has no need for the warning.
	AssertRunResult(t, tmcli.Run("run", "--quiet", HelperPath, "true"), RunExpected{})
}
