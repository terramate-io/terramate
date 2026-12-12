// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package generate_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/config"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/test/sandbox"
)

// BenchmarkGenerateResources loads the configuration and generates a file with
// many resources for multiple stacks, like terramate generate does.
func BenchmarkGenerateResources(b *testing.B) {
	const numStacks = 10

	for _, numResources := range []int{20, 200} {
		for _, bc := range []struct {
			name      string
			annotated bool
			enabled   bool
		}{
			{name: "plain"},
			{name: "annotated", annotated: true},
			{name: "annotated_enabled", annotated: true, enabled: true},
		} {
			b.Run(fmt.Sprintf("%s/resources=%d", bc.name, numResources), func(b *testing.B) {
				s := sandbox.NoGit(b, true)
				layout := []string{"f:gen.tm:" + resourcesConfig(numResources, bc.annotated)}
				if bc.enabled {
					layout = append(layout, "f:annotations.tm:terramate {\n  config {\n    generate {\n      hcl_linter_annotations = true\n    }\n  }\n}\n")
				}
				for i := 0; i < numStacks; i++ {
					layout = append(layout, fmt.Sprintf("s:stacks/s%d", i))
				}
				s.BuildTree(layout)
				generateAPI := newGenerateAPIForTest(b)

				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					root, err := config.LoadRoot(s.RootDir(), false)
					assert.NoError(b, err)
					report := generateAPI.Do(root, project.NewPath("/"), 0, project.NewPath("/vendor"), nil)
					if report.HasFailures() {
						b.Fatal(report.Full())
					}
				}
			})
		}
	}
}

func resourcesConfig(numResources int, annotated bool) string {
	var code strings.Builder
	code.WriteString("globals {\n  env = \"prod\"\n}\ngenerate_hcl \"main.tf\" {\n  content {\n")
	for i := 0; i < numResources; i++ {
		// The other comments have the same size, so that only the annotations differ.
		above, beside := "# a comment of some one:", "# a-comment-of: "
		if annotated {
			above, beside = "# trivy:ignore:AWS-0028 ", "# tflint-ignore: "
		}
		fmt.Fprintf(&code, `
    %sabc
    resource "aws_instance" "web_%d" {
      ami           = var.ami
      instance_type = "t3.${global.env}"
      subnet_ids    = [var.subnet_a, var.subnet_b] %srule_a
      tags = merge(var.tags, {
        name = "web-%d"
        env  = global.env
      })
      root_block_device {
        encrypted   = var.encrypted
        volume_size = 100
      }
    }
`, above, i, beside, i)
	}
	code.WriteString("  }\n}\n")
	return code.String()
}
