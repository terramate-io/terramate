// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"fmt"
	"strings"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/ext/customdecode"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// tryFunc returns the function try, as OpenTofu has it. try stops at the
// first argument that does not fail, and it also stops at one whose value is
// not known. The calls of reading functions in the arguments after that are
// not evaluated then, so the files that they read are not known.
func (s *scope) tryFunc() function.Function {
	return function.New(&function.Spec{
		VarParam: &function.Parameter{
			Name: "expressions",
			Type: customdecode.ExpressionClosureType,
		},
		Type: func(args []cty.Value) (cty.Type, error) {
			val, err := s.try(args, false)
			if err != nil {
				return cty.NilType, err
			}
			return val.Type(), nil
		},
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			return s.try(args, true)
		},
	})
}

// try evaluates the arguments of try. With count, it records that reading
// functions are not called when it stops at a value that is not known. The
// arguments are evaluated twice, once for the type and once for the value,
// so only one of them counts.
func (s *scope) try(args []cty.Value, count bool) (cty.Value, error) {
	if len(args) == 0 {
		return cty.NilVal, errors.E("at least one argument is required")
	}
	var diags hcl.Diagnostics
	for i, arg := range args {
		closure := customdecode.ExpressionClosureFromVal(arg)
		val, moreDiags := closure.Value()
		diags = append(diags, moreDiags...)
		if moreDiags.HasErrors() {
			continue
		}
		if !val.IsWhollyKnown() {
			if count && callsReadingFunc(args[i+1:]) {
				s.run.unknownReads++
				s.run.reason("try does not evaluate the arguments after one whose value is not known")
			}
			return cty.DynamicVal, nil
		}
		return val, nil
	}

	var buf strings.Builder
	buf.WriteString("no expression succeeded:\n")
	for _, diag := range diags {
		if diag.Subject != nil {
			fmt.Fprintf(&buf, "- %s (at %s)\n  %s\n", diag.Summary, diag.Subject, diag.Detail)
		} else {
			fmt.Fprintf(&buf, "- %s\n  %s\n", diag.Summary, diag.Detail)
		}
	}
	buf.WriteString("\nAt least one expression must produce a successful result")
	return cty.NilVal, errors.E("%s", buf.String())
}

// callsReadingFunc tells if one of the arguments of try calls a function
// that reads or locates files, or renders a template.
func callsReadingFunc(args []cty.Value) bool {
	for _, arg := range args {
		expr, ok := customdecode.ExpressionClosureFromVal(arg).Expression.(hclsyntax.Expression)
		if !ok {
			return true
		}
		if readsFiles(expr) {
			return true
		}
	}
	return false
}

// readsFiles tells if the expression calls a function that reads or locates
// files, or renders a template.
func readsFiles(expr hclsyntax.Expression) bool {
	found := false
	_ = hclsyntax.VisitAll(expr, func(node hclsyntax.Node) hcl.Diagnostics {
		if call, ok := node.(*hclsyntax.FunctionCallExpr); ok {
			found = found || isTrackedFunc(call.Name) || rendersTemplate(call.Name)
		}
		return nil
	})
	return found
}
