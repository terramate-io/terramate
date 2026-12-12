// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package genhcl_test

import (
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/madlambda/spells/assert"

	"github.com/terramate-io/terramate/config"
	"github.com/terramate-io/terramate/generate/genhcl"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/stack"
	"github.com/terramate-io/terramate/test/sandbox"
)

type annotationsTestcase struct {
	name   string
	layout []string
	want   string
}

func TestGenerateHCLAnnotationsOfBlocksAndAttributes(t *testing.T) {
	t.Parallel()

	for _, tc := range []annotationsTestcase{
		{
			name: "annotations above blocks and attributes move with them",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    # tflint-ignore: on_block
    resource "a" "b" {
      # tflint-ignore: on_z
      z = 1
      // tfsec:ignore:on-a
      a = 2
      /* trivy:ignore:on-nested */
      nested {
        c = 3
      }
    }
  }
}`},
			want: `# tflint-ignore: on_block
resource "a" "b" {
  // tfsec:ignore:on-a
  a = 2
  # tflint-ignore: on_z
  z = 1
  /* trivy:ignore:on-nested */
  nested {
    c = 3
  }
}`,
		},
		{
			name: "other comments are not generated",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    # about the tflint-ignore annotation, and trivy: nothing
    a = 1 # internal
    # internal
    b = "# tflint-ignore: in_string"
  }
  # tflint-ignore: outside_of_content
}`},
			want: `a = 1
b = "# tflint-ignore: in_string"`,
		},
		{
			name: "annotations on the line of an element go above it",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    resource "a" "b" { # tflint-ignore: on_open
      b = 1 # trivy:ignore:on-b
      a = 2
    }
  }
}`},
			want: `# tflint-ignore: on_open
resource "a" "b" {
  a = 2
  # trivy:ignore:on-b
  b = 1
}`,
		},
		{
			// Trivy ignores the issues of everything inside of an element, while
			// TFLint only ignores the issues of a single line.
			name: "elements that are split into multiple lines repeat the annotations of TFLint",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    locals { a = var.a } # tflint-ignore: on_locals # trivy:ignore:on-locals
    b = [var.b, { c = var.c }] # tflint-ignore: on_b
    d = [var.d] # trivy:ignore:on-d
  }
}`},
			want: `# tflint-ignore: on_b
b = [
  # tflint-ignore: on_b
  var.b,
  # tflint-ignore: on_b
  {
    # tflint-ignore: on_b
    c = var.c
  },
]
# trivy:ignore:on-d
d = [
  var.d,
]
# tflint-ignore: on_locals # trivy:ignore:on-locals
locals {
  # tflint-ignore: on_locals # trivy:ignore:on-locals
  a = var.a
}`,
		},
		{
			name: "checkov annotations stay inside of the block",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    resource "a" "b" { # checkov:skip=CKV_1:on open
      # checkov:skip=CKV_2:alone

      a = 1
      # bridgecrew:skip=CKV_3:at the end
    }
    resource "a" "empty" {
      #checkov:skip=CKV_4
    }
  }
}`},
			want: `resource "a" "b" {
  # checkov:skip=CKV_1:on open
  # checkov:skip=CKV_2:alone
  a = 1
  # bridgecrew:skip=CKV_3:at the end
}
resource "a" "empty" {
  #checkov:skip=CKV_4
}`,
		},
		{
			// TFLint and Trivy only read the line above, so there is no order of
			// separate lines that works for both.
			name: "annotations of an element with one of TFLint share a line",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    # checkov:skip=CKV_1:reason
    # tflint-ignore: rule_a, rule_b # too new
    # trivy:exp:2030-01-01:ignore:rule
    a = 1 /* old: tflint-ignore: rule_c */
  }
}`},
			want: `# checkov:skip=CKV_1:reason
# tflint-ignore: rule_a, rule_b, rule_c # too new # trivy:exp:2030-01-01:ignore:rule # old:
a = 1`,
		},
		{
			name: "annotations of Trivy get a line each",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    # trivy:ignore:rule-a
    # internal
    # tfsec:ignore:rule-b
    a = 1 // trivy:ignore:rule-c
  }
}`},
			want: `# trivy:ignore:rule-a
# tfsec:ignore:rule-b
// trivy:ignore:rule-c
a = 1`,
		},
		{
			name: "annotation after a heredoc belongs to the next attribute",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    z = <<-EOT
      text
    EOT
    # tflint-ignore: on_a
    a = 1
  }
}`},
			want: `# tflint-ignore: on_a
a = 1
z = <<-EOT
text
EOT
`,
		},
		{
			name: "annotations of an imported file",
			layout: []string{
				`f:modules/gen.tm:generate_hcl "main.tf" {
  content {
    # tflint-ignore: on_a
    a = 1
  }
}`,
				`f:other/import.tm:import {
  source = "/modules/gen.tm"
}`,
				`f:stack/import.tm:import {
  source = "/other/import.tm"
}`},
			want: `# tflint-ignore: on_a
a = 1`,
		},
	} {
		tc.run(t)
	}
}

func TestGenerateHCLAnnotationsInsideExpressions(t *testing.T) {
	t.Parallel()

	for _, tc := range []annotationsTestcase{
		{
			name: "evaluated object",
			layout: []string{`f:globals.tm:globals {
  key = "c"
  val = "x"
}`, `f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = { # tflint-ignore: on_a
      z = global.val
      # tflint-ignore: on_list
      "list item" = [1, 2] # trivy:ignore:on-list
      (global.key) = { # trivy:ignore:on-c
        # tflint-ignore: on_nested
        nested = true
      }
      # tflint-ignore: on_number
      1 = "number"
    }
  }
}`},
			want: `# tflint-ignore: on_a
a = {
  # tflint-ignore: on_number
  "1" = "number"
  # trivy:ignore:on-c
  c = {
    # tflint-ignore: on_nested
    nested = true
  }
  # tflint-ignore: on_list # trivy:ignore:on-list
  "list item" = [
    # tflint-ignore: on_list
    1,
    # tflint-ignore: on_list
    2,
  ]
  z = "x"
}`,
		},
		{
			name: "partially evaluated object",
			layout: []string{`f:globals.tm:globals {
  val = "x"
}`, `f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = {
      list = [1]
      # tflint-ignore: on_z
      z = var.z
      # tflint-ignore: on_b
      b = global.val
    }
  }
}`},
			want: `a = {
  list = [
    1,
  ]
  # tflint-ignore: on_z
  z = var.z
  # tflint-ignore: on_b
  b = "x"
}`,
		},
		{
			name: "evaluated and partially evaluated lists",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = [
      # tflint-ignore: on_1
      1,
      2, # tflint-ignore: on_2
      { # tflint-ignore: on_object
        b = 1
      },
      3, 4, # tflint-ignore: on_3_and_4
    ]
    b = [ # tflint-ignore: on_b
      var.a,
      # tflint-ignore: on_var_b
      var.b,
    ]
  }
}`},
			want: `a = [
  # tflint-ignore: on_1
  1,
  # tflint-ignore: on_2
  2,
  # tflint-ignore: on_object
  {
    b = 1
  },
  # tflint-ignore: on_3_and_4
  3,
  # tflint-ignore: on_3_and_4
  4,
]
# tflint-ignore: on_b
b = [
  var.a,
  # tflint-ignore: on_var_b
  var.b,
]`,
		},
		{
			name: "function arguments and parentheses",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = merge(var.tags, ({
      # tflint-ignore: on_b
      b = 1
    }), [
      # tflint-ignore: on_list
      var.list,
    ]...)
    c = ({
      # tflint-ignore: on_d
      d = 1
    })
  }
}`},
			want: `a = merge(var.tags, ({
  # tflint-ignore: on_b
  b = 1
  }), [
  # tflint-ignore: on_list
  var.list,
]...)
c = {
  # tflint-ignore: on_d
  d = 1
}`,
		},
		{
			name: "above function arguments",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = merge(
      # tflint-ignore: on_object
      { b = var.b },
      # trivy:ignore:on-list
      [1],
      var.c, # tflint-ignore: on_c
    )
  }
}`},
			want: `a = merge(
  # tflint-ignore: on_object
  {
    # tflint-ignore: on_object
    b = var.b
  },
  # trivy:ignore:on-list
  [
    1,
  ],
  # tflint-ignore: on_c
var.c)`,
		},
		{
			name: "conditionals",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = var.a ? {
      # tflint-ignore: on_b
      b = 1
      } : {
      # tflint-ignore: on_c
      c = 1
    }
    d = true ? {
      # tflint-ignore: on_e
      e = [
        # tflint-ignore: on_1
        1
      ]
      } : {
      # tflint-ignore: not_selected
      f = [1, 2]
    }
  }
}`},
			want: `a = var.a ? {
  # tflint-ignore: on_b
  b = 1
  } : {
  # tflint-ignore: on_c
  c = 1
}
d = {
  # tflint-ignore: on_e
  e = [
    # tflint-ignore: on_1
    1,
  ]
}`,
		},
		{
			name: "checkov annotations go above of the expression, inside of its block",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    resource "a" "b" {
      a = tm_merge({
        # checkov:skip=CKV_1:reason
        b = 1
      })
    }
  }
}`},
			want: `resource "a" "b" {
  # checkov:skip=CKV_1:reason
  a = {
    b = 1
  }
}`,
		},
		{
			name: "null value",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = {
      # tflint-ignore: on_null
      b = null
    }
  }
}`},
			want: `a = {
  # tflint-ignore: on_null
  b = null
}`,
		},
	} {
		tc.run(t)
	}
}

func TestGenerateHCLAnnotationsOfDynamicBlocks(t *testing.T) {
	t.Parallel()

	for _, tc := range []annotationsTestcase{
		{
			name: "every generated block gets the annotations",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    # tflint-ignore: on_block
    tm_dynamic "block" {
      for_each = ["a", "b"]
      iterator = it
      content {
        # tflint-ignore: on_name
        name = it.value
        obj = {
          # tflint-ignore: on_key
          key = it.value
        }
      }
    }
  }
}`},
			want: `# tflint-ignore: on_block
block {
  # tflint-ignore: on_name
  name = "a"
  obj = {
    # tflint-ignore: on_key
    key = "a"
  }
}
# tflint-ignore: on_block
block {
  # tflint-ignore: on_name
  name = "b"
  obj = {
    # tflint-ignore: on_key
    key = "b"
  }
}`,
		},
		{
			name: "annotations between the attributes of tm_dynamic belong to the generated block",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    tm_dynamic "block" { # trivy:ignore:on-open
      # checkov:skip=CKV_1:reason
      labels = ["a"] # trivy:ignore:on-labels
      # trivy:ignore:on-content
      content { # checkov:skip=CKV_2:reason
        a = 1
      }
    }
  }
}`},
			want: `# trivy:ignore:on-open
# trivy:ignore:on-labels
# trivy:ignore:on-content
block "a" {
  # checkov:skip=CKV_1:reason
  # checkov:skip=CKV_2:reason
  a = 1
}`,
		},
		{
			name: "evaluated attributes",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    tm_dynamic "block" {
      attributes = {
        # tflint-ignore: on_b
        b = {
          # tflint-ignore: on_nested
          nested = 1
        }
        a = 2 # tflint-ignore: on_a
        # checkov:skip=CKV_1:reason
      }
      content {
        c = 3
      }
    }
  }
}`},
			want: `block {
  # checkov:skip=CKV_1:reason
  # tflint-ignore: on_a
  a = 2
  # tflint-ignore: on_b
  b = {
    # tflint-ignore: on_nested
    nested = 1
  }
  c = 3
}`,
		},
		{
			name: "duplicated key in attributes",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    tm_dynamic "block" {
      attributes = {
        # tflint-ignore: replaced
        a = var.a
        b = var.b
        # tflint-ignore: on_a
        a = var.c
      }
    }
  }
}`},
			want: `block {
  # tflint-ignore: on_a
  a = var.c
  b = var.b
}`,
		},
		{
			name: "partially evaluated attributes",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    tm_dynamic "block" {
      attributes = { # trivy:ignore:on-attributes
        # tflint-ignore: on_b
        b = {
          # tflint-ignore: on_nested
          nested = var.a
        }
      }
    }
  }
}`},
			want: `# trivy:ignore:on-attributes
block {
  # tflint-ignore: on_b
  b = {
    # tflint-ignore: on_nested
    nested = var.a
  }
}`,
		},
	} {
		tc.run(t)
	}
}

func TestGenerateHCLAnnotationsOfTmGenFile(t *testing.T) {
	t.Parallel()

	annotationsTestcase{
		name: "annotations of the whole file",
		layout: []string{
			`f:terramate.tm:terramate {
  config {
    experiments = ["tmgen"]
  }
}`,
			`f:stack/main.tf.tmgen:# tflint-ignore: on_block
variable "a" {
  # tflint-ignore: on_type
  type = string
}
# checkov:skip=CKV_1:at the end
`},
		want: `# tflint-ignore: on_block
variable "a" {
  # tflint-ignore: on_type
  type = string
}
# checkov:skip=CKV_1:at the end`,
	}.run(t)
}

func TestGenerateHCLUnplacedAnnotations(t *testing.T) {
	t.Parallel()

	got := loadAnnotated(t, []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    # tflint-ignore: placed
    a = tm_merge({ # tflint-ignore: placed_too
      # tflint-ignore: in_function
      b = 1
    }, {})

    # Like in Terraform code, an annotation only applies to its own line and to
    # the line below.

    # tflint-ignore: above_blank_line

    c = [
      1
    ] # trivy:ignore:end-of-element

    # The annotations of code that is not generated are not reported.
    # tflint-ignore: no_items
    tm_dynamic "block" {
      for_each = []
      content {
        # tflint-ignore: no_items
        a = 1
      }
    }
    tm_dynamic "block" {
      condition = false
      content {
        # tflint-ignore: no_condition
        a = 1
      }
    }
    d = false ? {
      # tflint-ignore: not_selected
      a = 1
    } : null
    # tflint-ignore: end_of_content
  }
}

generate_hcl "other.tf" {
  condition = false
  content {
    a = tm_merge({
      # tflint-ignore: not_generated
      b = 1
    })
  }
}`})

	assert.EqualInts(t, 2, len(got))
	assertHCLEquals(t, got[0].Body(), `# tflint-ignore: placed, placed_too
a = {
  b = 1
}
c = [
  1,
]
d = null`)

	var unplaced []string
	for _, annotation := range got[0].UnplacedAnnotations() {
		assert.EqualStrings(t, "/stack/gen.tm", annotation.Range.Path().String())
		unplaced = append(unplaced, fmt.Sprintf("%d: %s", annotation.Range.Start().Line(), annotation.Text))
	}
	want := []string{
		"5: # tflint-ignore: in_function",
		"12: # tflint-ignore: above_blank_line",
		"16: # trivy:ignore:end-of-element",
		"38: # tflint-ignore: end_of_content",
	}
	if diff := cmp.Diff(want, unplaced); diff != "" {
		t.Errorf("unplaced annotations (-want +got):\n%s", diff)
	}

	assert.EqualInts(t, 0, len(got[1].UnplacedAnnotations()))
}

func TestGenerateHCLAnnotationsAreOptIn(t *testing.T) {
	t.Parallel()

	for name, layout := range map[string][]string{
		"by default": nil,
		"disabled":   {linterAnnotationsConfig(false)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := loadGenHCL(t, append(layout, `f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    # tflint-ignore: on_a
    a = tm_merge({
      # tflint-ignore: in_function
      b = 1
    })
  }
}`))
			assert.EqualInts(t, 1, len(got))
			assertHCLEquals(t, got[0].Body(), `a = {
  b = 1
}`)
			assert.EqualInts(t, 0, len(got[0].UnplacedAnnotations()))
		})
	}
}

func (tc annotationsTestcase) run(t *testing.T) {
	t.Helper()
	t.Run(tc.name, func(t *testing.T) {
		t.Parallel()

		got := loadAnnotated(t, tc.layout)
		assert.EqualInts(t, 1, len(got), "generated files: %v", got)
		assertHCLEquals(t, got[0].Body(), tc.want)
	})
}

func linterAnnotationsConfig(enabled bool) string {
	return fmt.Sprintf(`f:annotations.tm:terramate {
  config {
    generate {
      hcl_linter_annotations = %t
    }
  }
}`, enabled)
}

func loadAnnotated(t *testing.T, layout []string) []genhcl.HCL {
	t.Helper()
	return loadGenHCL(t, append([]string{linterAnnotationsConfig(true)}, layout...))
}

func loadGenHCL(t *testing.T, layout []string) []genhcl.HCL {
	t.Helper()

	s := sandbox.NoGit(t, true)
	s.BuildTree(append([]string{"s:stack"}, layout...))

	root, err := config.LoadRoot(s.RootDir(), false)
	assert.NoError(t, err)

	st := s.LoadStacks()[0].Stack
	evalctx := stack.NewEvalCtx(root, st, s.LoadStackGlobals(root, st))
	got, err := genhcl.Load(root, st, evalctx.Context, project.NewPath("/modules"), nil, nil, nil)
	assert.NoError(t, err)
	return got
}
