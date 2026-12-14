// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package genhcl_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/madlambda/spells/assert"

	"github.com/terramate-io/terramate/config"
	"github.com/terramate-io/terramate/generate/genhcl"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/stack"
	"github.com/terramate-io/terramate/test"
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
  # tflint-ignore: on_locals
  a = var.a
}`,
		},
		{
			name: "checkov annotations stay inside of the block",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    resource "a" "b" {
      # checkov:skip=CKV_2:alone

      a = 1
      nested { # checkov:skip=CKV_1:on open
        b = 1
      } # checkov:skip=CKV_5:on close
      # bridgecrew:skip=CKV_3:at the end
    }
    resource "a" "empty" {
      #checkov:skip=CKV_4
    }
  }
}`},
			want: `resource "a" "b" {
  # checkov:skip=CKV_2:alone
  a = 1
  nested {
    # checkov:skip=CKV_1:on open
    b = 1
  }
  # checkov:skip=CKV_5:on close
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
			name: "comments for several linters are split",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    resource "a" "b" {
      # trivy:ignore:unused # checkov:skip=CKV_1:above blank line

      a = 1 # why: tflint-ignore: on_a # checkov:skip=CKV_2:on a
      nested { /* checkov:skip=CKV_3:on nested
        tflint-ignore: on_nested */
        b = 1
      }
    }
    tm_dynamic "block" {
      content { # trivy:ignore:on-block # checkov:skip=CKV_4:on block
        c = 1
      }
    }
  }
}`},
			want: `resource "a" "b" {
  # checkov:skip=CKV_1:above blank line
  # why: tflint-ignore: on_a
  a = 1
  # checkov:skip=CKV_2:on a
  # tflint-ignore: on_nested
  nested {
    # checkov:skip=CKV_3:on nested
    b = 1
  }
}
# trivy:ignore:on-block
block {
  # checkov:skip=CKV_4:on block
  c = 1
}`,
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
			name: "annotations of TFLint cover all lines of an expression that is split",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = foo([var.a], var.b, var.c) # tflint-ignore: on_a
    b = foo(var.a, [var.b]) # tflint-ignore: on_b
    c = [for x in var.a : { b = x }] # tflint-ignore: on_c
    d = [var.a] == [var.b] # tflint-ignore: on_d
    e = "${jsonencode([var.a])}" # tflint-ignore: on_e
    f = foo([var.a], var.b, # tflint-ignore: on_f
      var.c)
    g = { x = tm_concat([1], [2]) } # tflint-ignore: on_g
  }
}`},
			want: `# tflint-ignore: on_a
a = foo([
  # tflint-ignore: on_a
  var.a,
  ],
  # tflint-ignore: on_a
  var.b,
  # tflint-ignore: on_a
var.c)
# tflint-ignore: on_b
b = foo(var.a, [
  # tflint-ignore: on_b
  var.b,
])
# tflint-ignore: on_c
c = [for x in var.a : {
  # tflint-ignore: on_c
  b = x
}]
# tflint-ignore: on_d
d = [
  # tflint-ignore: on_d
  var.a,
  ] == [
  # tflint-ignore: on_d
  var.b,
]
# tflint-ignore: on_e
e = "${jsonencode([var.a])}"
# tflint-ignore: on_f
f = foo([
  # tflint-ignore: on_f
  var.a,
  ],
  # tflint-ignore: on_f
var.b, var.c)
# tflint-ignore: on_g
g = {
  # tflint-ignore: on_g
  x = [
    # tflint-ignore: on_g
    1,
    # tflint-ignore: on_g
    2,
  ]
}`,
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
			name: "lines that are joined with the first line of an element",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = (
      var.a # tflint-ignore: on_a
    )
    # tflint-ignore: on_b
    b = var.b || (
      # tflint-ignore: on_c
      var.c ||
      var.d # tflint-ignore: on_d
    )
    b2 = (var.b ||
      var.c) # tflint-ignore: on_last
    c = (
      "known" # tflint-ignore: on_known
    )
    d = [
      (
        var.d # tflint-ignore: on_item
      ),
    ]
    e = {
      f = (
        var.f # tflint-ignore: on_f
      )
    }
    g = foo(var.a, (
      var.g # tflint-ignore: on_g
    ))
    tm_dynamic "block" {
      attributes = {
        h = (
          var.h # tflint-ignore: on_h
        )
      }
    }
  }
}`},
			want: `# tflint-ignore: on_a
a = (var.a)
# tflint-ignore: on_b, on_c, on_d
b = var.b || (var.c || var.d)
# tflint-ignore: on_last
b2 = (var.b || var.c)
# tflint-ignore: on_known
c = "known"
d = [
  # tflint-ignore: on_item
  (var.d),
]
e = {
  # tflint-ignore: on_f
  f = (var.f)
}
g = foo(var.a,
  # tflint-ignore: on_g
(var.g))
block {
  # tflint-ignore: on_h
  h = (var.h)
}`,
		},
		{
			name: "opening line of a list, object or function in parentheses",
			layout: []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = (
      [ # tflint-ignore: on_open
        # tflint-ignore: on_item
        var.a,
      ]
    )
    b = (
      { # tflint-ignore: on_known
        b = 1
      }
    )
    c = (
      var.c # tflint-ignore: on_condition
      ? { # tflint-ignore: on_true
        c = var.c
      }
      : {}
    )
    d = (
      [var.d] # tflint-ignore: on_line
    )
    e = (
      tm_concat([1], [2]) # tflint-ignore: on_tm
    )
    f = (
      foo( # tflint-ignore: on_foo
        # tflint-ignore: on_arg
        var.f,
      )
    )
  }
}`},
			want: `# tflint-ignore: on_open
a = ([
  # tflint-ignore: on_item
  var.a,
])
# tflint-ignore: on_known
b = {
  b = 1
}
# tflint-ignore: on_condition, on_true
c = (var.c ? {
  c = var.c
} : {})
# tflint-ignore: on_line
d = ([
  # tflint-ignore: on_line
  var.d,
])
# tflint-ignore: on_tm
e = [
  # tflint-ignore: on_tm
  1,
  # tflint-ignore: on_tm
  2,
]
# tflint-ignore: on_foo
f = (foo(
  # tflint-ignore: on_arg
var.f))`,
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
	test.AssertDiff(t, unplaced, []string{
		"5: # tflint-ignore: in_function",
		"12: # tflint-ignore: above_blank_line",
		"16: # trivy:ignore:end-of-element",
		"38: # tflint-ignore: end_of_content",
	})

	assert.EqualInts(t, 0, len(got[1].UnplacedAnnotations()))
}

func TestGenerateHCLAnnotationsOfJoinedLinesWithoutEffect(t *testing.T) {
	t.Parallel()

	// These annotations don't hide any issue in the source, or the line they
	// apply to isn't joined with the first one. If they were placed above of the
	// attribute, then they would start to hide its issues.
	got := loadAnnotated(t, []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = (
      var.a
    ) # tflint-ignore: closing_parenthesis
    b = foo(
      var.b
    ) # tflint-ignore: closing_call
    c = (
      var.c # trivy:ignore:not-an-element
    )
    d = [var.d] == (
      var.d # tflint-ignore: last_line
    )
    e = true ? 1 : (
      2 # tflint-ignore: not_selected
    )
    e2 = true ? 1 : (
      2) # tflint-ignore: after_not_selected
    e3 = (
      foo([1]) ? 1
      : { # tflint-ignore: after_split
        b = 1
      }
    )
    f = [
    ] # tflint-ignore: closing_bracket
  }
}`})
	assert.EqualInts(t, 1, len(got))
	assertHCLEquals(t, got[0].Body(), `a = (var.a)
b = foo(var.b)
c = (var.c)
d = [
  var.d,
] == (var.d)
e  = 1
e2 = 1
e3 = (foo([
  1,
  ]) ? 1 : {
  b = 1
})
f = [
]`)

	var unplaced []string
	for _, annotation := range got[0].UnplacedAnnotations() {
		unplaced = append(unplaced, annotation.Text)
	}
	test.AssertDiff(t, unplaced, []string{
		"# tflint-ignore: closing_parenthesis",
		"# tflint-ignore: closing_call",
		"# trivy:ignore:not-an-element",
		"# tflint-ignore: last_line",
		"# tflint-ignore: after_not_selected",
		"# tflint-ignore: after_split",
		"# tflint-ignore: closing_bracket",
	})
}

func TestGenerateHCLAnnotationsOfSeveralLintersInOneComment(t *testing.T) {
	t.Parallel()

	// An annotation must not start to have an effect because it's separated from
	// the other ones. TFLint only reads the first of its annotations in a comment,
	// and it reads everything up to the next # as rules.
	got := loadAnnotated(t, []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = (
      var.a # tflint-ignore: joined # trivy:ignore:inside-parentheses
    )
    b = (
      var.b # trivy:ignore:before # tflint-ignore: joined
    )
    c = var.c # tflint-ignore: rule_a # trivy:ignore:rule-b
    d = var.d # tflint-ignore: first # trivy:ignore:rule-b # tflint-ignore: second
    e = var.e # tflint-ignore: no_separator trivy:ignore:rule-b
    f = var.f # tflint-ignore: rule_a, trivy:ignore:rule-b
  }
}`})
	assert.EqualInts(t, 1, len(got))
	assertHCLEquals(t, got[0].Body(), `# tflint-ignore: joined
a = (var.a)
# tflint-ignore: joined
b = (var.b)
# tflint-ignore: rule_a # trivy:ignore:rule-b
c = var.c
# tflint-ignore: first # trivy:ignore:rule-b
d = var.d
# trivy:ignore:rule-b
e = var.e
# tflint-ignore: rule_a # trivy:ignore:rule-b
f = var.f`)

	var unplaced []string
	for _, annotation := range got[0].UnplacedAnnotations() {
		unplaced = append(unplaced, annotation.Text)
	}
	test.AssertDiff(t, unplaced, []string{
		"# trivy:ignore:inside-parentheses",
		"# trivy:ignore:before",
		"# tflint-ignore: second",
		"# tflint-ignore: no_separator",
	})
}

func TestGenerateHCLAnnotationsOfReplacedElements(t *testing.T) {
	t.Parallel()

	// The items and arguments are not part of the generated code, only the value
	// that was evaluated from them. Their annotations must not hide the issues of
	// the attribute.
	got := loadAnnotated(t, []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = tm_length([
      1, # tflint-ignore: item
    ])
    b = tm_upper(
      "b" # tflint-ignore: argument
    )
    c = [
      1, # tflint-ignore: index
    ][0]
    d = {
      d = 1 # tflint-ignore: attribute
    }.d
    e = [
      1 # tflint-ignore: operand
    ] == [2]
    f = var.f || tm_contains([
      1 # tflint-ignore: in_partially_evaluated
    ], 1)
    g = (
      tm_upper("g") # tflint-ignore: placed_call
    )
    h = "${jsonencode([
      var.h # tflint-ignore: placed_template
    ])}"
  }
}`})
	assert.EqualInts(t, 1, len(got))
	assertHCLEquals(t, got[0].Body(), `a = 1
b = "B"
c = 1
d = 1
e = false
f = var.f || true
# tflint-ignore: placed_call
g = "G"
# tflint-ignore: placed_template
h = "${jsonencode([var.h])}"`)

	var unplaced []string
	for _, annotation := range got[0].UnplacedAnnotations() {
		unplaced = append(unplaced, annotation.Text)
	}
	test.AssertDiff(t, unplaced, []string{
		"# tflint-ignore: item",
		"# tflint-ignore: argument",
		"# tflint-ignore: index",
		"# tflint-ignore: attribute",
		"# tflint-ignore: operand",
		"# tflint-ignore: in_partially_evaluated",
	})
}

func TestGenerateHCLAnnotationsOfReplacedOperands(t *testing.T) {
	t.Parallel()

	// Only a part of these values is known. The annotations in the part that is
	// replaced by its value must not hide the issues of the remaining part.
	got := loadAnnotated(t, []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    a = var.a || [
      1, # tflint-ignore: index
    ][0] == 1
    b = var.b || [for x in [1] :
      x # tflint-ignore: for
    ][0] == 1
    c = var.c || {
      c = 1 # tflint-ignore: attribute
    }.c == 1
    d = foo([
      1, # tflint-ignore: argument
    ][0], var.d)
    e = foo(true ? 1 : [
      2, # tflint-ignore: nested_conditional
    ][0], var.e)
    f = (
      1 +
      2 # tflint-ignore: operand
    )
    g = var.g || (
      [1][0] == 1 # tflint-ignore: placed_value
    )
    h = [
      var.h, # tflint-ignore: split_list
    ][0]
    i = (
      true
      ? "i" # tflint-ignore: placed_branch
      : "j"
    )
  }
}`})
	assert.EqualInts(t, 1, len(got))
	assertHCLEquals(t, got[0].Body(), `a = var.a || 1 == 1
b = var.b || 1 == 1
c = var.c || 1 == 1
d = foo(1, var.d)
e = foo(true ? 1 : 2, var.e)
f = 3
# tflint-ignore: placed_value
g = var.g || (1 == 1)
h = [
  var.h,
][0]
# tflint-ignore: placed_branch
i = "i"`)

	var unplaced []string
	for _, annotation := range got[0].UnplacedAnnotations() {
		unplaced = append(unplaced, annotation.Text)
	}
	test.AssertDiff(t, unplaced, []string{
		"# tflint-ignore: index",
		"# tflint-ignore: for",
		"# tflint-ignore: attribute",
		"# tflint-ignore: argument",
		"# tflint-ignore: nested_conditional",
		"# tflint-ignore: operand",
		"# tflint-ignore: split_list",
	})
}

func TestGenerateHCLAnnotationsThatDoNotCoverAllLines(t *testing.T) {
	t.Parallel()

	got := loadAnnotated(t, []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    # There is no valid place for a comment above of the else branch.
    a = var.a ? [1] : var.b # tflint-ignore: on_a
    b = var.a ? var.b : [1] # tflint-ignore: on_b
    c = var.a ? [1] : var.b # trivy:ignore:on-c
  }
}`})
	assert.EqualInts(t, 1, len(got))
	assertHCLEquals(t, got[0].Body(), `# tflint-ignore: on_a
a = var.a ? [
  # tflint-ignore: on_a
  1,
] : var.b
# tflint-ignore: on_b
b = var.a ? var.b : [
  # tflint-ignore: on_b
  1,
]
# trivy:ignore:on-c
c = var.a ? [
  1,
] : var.b`)

	unplaced := got[0].UnplacedAnnotations()
	assert.EqualInts(t, 1, len(unplaced), "annotations: %v", unplaced)
	assert.EqualStrings(t, "# tflint-ignore: on_a", unplaced[0].Text)
	assert.IsTrue(t, unplaced[0].Partial, "annotation must be partially placed")
}

func TestGenerateHCLAnnotationsThatCheckovIgnores(t *testing.T) {
	t.Parallel()

	// Checkov only reads the lines between the first and the last one of a
	// top-level block.
	got := loadAnnotated(t, []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    resource "a" "b" { # tflint-ignore: on_block # checkov:skip=CKV_1:on open
      a = 1
      b = 1
    } # checkov:skip=CKV_2:on close
    tm_dynamic "resource" { # checkov:skip=CKV_3:on open
      labels = ["a", "c"]
      content {
        a = 1
      }
    }
  }
}`})
	assert.EqualInts(t, 1, len(got))
	assertHCLEquals(t, got[0].Body(), `# tflint-ignore: on_block
resource "a" "b" {
  a = 1
  b = 1
}
resource "a" "c" {
  a = 1
}`)

	var unplaced []string
	for _, annotation := range got[0].UnplacedAnnotations() {
		unplaced = append(unplaced, annotation.Text)
	}
	test.AssertDiff(t, unplaced, []string{
		"# checkov:skip=CKV_1:on open",
		"# checkov:skip=CKV_2:on close",
		"# checkov:skip=CKV_3:on open",
	})
}

func TestGenerateHCLAnnotationsOfCheckovInMultilineComments(t *testing.T) {
	t.Parallel()

	// Checkov reads the comment line by line, so what matters is the line of each
	// annotation and not the one where the comment starts.
	got := loadAnnotated(t, []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    resource "a" "first" { /* why
      checkov:skip=CKV_1:second line */
      a = 1
    }
    resource "a" "last" {
      a = 1
      /* why
      checkov:skip=CKV_2:last line */ }
    resource "a" "mixed" { /* checkov:skip=CKV_3:first line
      checkov:skip=CKV_4:second line */
      a = 1
      /* checkov:skip=CKV_5:inside
      checkov:skip=CKV_6:last line */ }
    resource "a" "other" {
      a = 1
      /* why
      checkov:skip=CKV_7:last line # trivy:ignore:unused */ }
  }
}`})
	assert.EqualInts(t, 1, len(got))
	assertHCLEquals(t, got[0].Body(), `resource "a" "first" {
  /* why
      checkov:skip=CKV_1:second line */
  a = 1
}
resource "a" "last" {
  a = 1
}
resource "a" "mixed" {
  # checkov:skip=CKV_4:second line
  a = 1
  # checkov:skip=CKV_5:inside
}
resource "a" "other" {
  a = 1
}`)

	var unplaced []string
	for _, annotation := range got[0].UnplacedAnnotations() {
		unplaced = append(unplaced, annotation.Text)
	}
	test.AssertDiff(t, unplaced, []string{
		"/* why\n      checkov:skip=CKV_2:last line */",
		"# checkov:skip=CKV_3:first line",
		"# checkov:skip=CKV_6:last line",
		"# why checkov:skip=CKV_7:last line",
		"# trivy:ignore:unused",
	})
}

func TestGenerateHCLAnnotationsOfCheckovOnTheSameLine(t *testing.T) {
	t.Parallel()

	// Checkov only reads the first annotation of a line. The other ones must not
	// start to have an effect because they get their own line.
	got := loadAnnotated(t, []string{`f:stack/gen.tm:generate_hcl "main.tf" {
  content {
    resource "a" "b" {
      a = 1 # checkov:skip=CKV_1:a # trivy:ignore:rule # checkov:skip=CKV_2:b
      b = 1 /* checkov:skip=CKV_3:a */ # checkov:skip=CKV_4:b
    }
  }
}`})
	assert.EqualInts(t, 1, len(got))
	assertHCLEquals(t, got[0].Body(), `resource "a" "b" {
  # trivy:ignore:rule
  a = 1
  # checkov:skip=CKV_1:a
  b = 1
  /* checkov:skip=CKV_3:a */
}`)

	var unplaced []string
	for _, annotation := range got[0].UnplacedAnnotations() {
		unplaced = append(unplaced, annotation.Text)
	}
	test.AssertDiff(t, unplaced, []string{
		"# checkov:skip=CKV_2:b",
		"# checkov:skip=CKV_4:b",
	})
}

func TestGenerateHCLAnnotationsAreExperimental(t *testing.T) {
	t.Parallel()

	for name, layout := range map[string][]string{
		"no experiments":    nil,
		"other experiments": {experimentsConfig("scripts")},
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

func experimentsConfig(names ...string) string {
	return fmt.Sprintf(`f:experiments.tm:terramate {
  config {
    experiments = ["%s"]
  }
}`, strings.Join(names, `", "`))
}

func loadAnnotated(t *testing.T, layout []string) []genhcl.HCL {
	t.Helper()
	return loadGenHCL(t, append([]string{experimentsConfig("linter-annotations", "tmgen")}, layout...))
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
