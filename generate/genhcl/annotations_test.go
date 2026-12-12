// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package genhcl_test

import (
	"testing"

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
    } # trivy:ignore:on-close
    locals { a = 1 } # tflint-ignore: one_line
  }
}`},
			want: `# trivy:ignore:on-close
# tflint-ignore: on_open
resource "a" "b" {
  a = 2
  # trivy:ignore:on-b
  b = 1
}
# tflint-ignore: one_line
locals {
  a = 1
}`,
		},
		{
			name: "annotation on the line of content belongs to the first element",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content { # tflint-ignore: on_a
    a = 1
  }
}`},
			want: `# tflint-ignore: on_a
a = 1`,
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
			// TFLint only reads the annotation that is directly above.
			name: "the annotation of TFLint is the closest one",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    # tflint-ignore: rule
    # trivy:exp:2030-01-01:ignore:rule
    a = 1 # tfsec:ignore:rule
  }
}`},
			want: `# trivy:exp:2030-01-01:ignore:rule
# tfsec:ignore:rule
# tflint-ignore: rule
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
      # tflint-ignore: at_the_end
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
  # trivy:ignore:on-list
  # tflint-ignore: on_list
  "list item" = [
    1,
    2,
  ]
  z = "x"
  # tflint-ignore: at_the_end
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
      { b = 1 }, # tflint-ignore: on_object
      # tflint-ignore: at_the_end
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
  # tflint-ignore: at_the_end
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
        # checkov:skip=CKV_1:at the end
      }
      content {
        c = 3
      }
    }
  }
}`},
			want: `block {
  # tflint-ignore: on_a
  a = 2
  # tflint-ignore: on_b
  b = {
    # tflint-ignore: on_nested
    nested = 1
  }
  # checkov:skip=CKV_1:at the end
  c = 3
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

    # The annotations of blocks that are not generated are not reported.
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
	assertHCLEquals(t, got[0].Body(), `# tflint-ignore: placed
# tflint-ignore: placed_too
a = {
  b = 1
}`)

	unplaced := got[0].UnplacedAnnotations()
	assert.EqualInts(t, 1, len(unplaced), "unplaced annotations: %v", unplaced)
	assert.EqualStrings(t, "# tflint-ignore: in_function", unplaced[0].Text)
	assert.EqualStrings(t, "/stack/gen.tm", unplaced[0].Range.Path().String())
	assert.EqualInts(t, 5, unplaced[0].Range.Start().Line())

	assert.EqualInts(t, 0, len(got[1].UnplacedAnnotations()))
}

func (tc annotationsTestcase) run(t *testing.T) {
	t.Helper()
	t.Run(tc.name, func(t *testing.T) {
		t.Parallel()

		got := loadAnnotated(t, tc.layout)
		if len(got) != 1 {
			t.Fatalf("got %d generated files, want 1: %v", len(got), got)
		}
		assertHCLEquals(t, got[0].Body(), tc.want)
	})
}

func loadAnnotated(t *testing.T, layout []string) []genhcl.HCL {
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
