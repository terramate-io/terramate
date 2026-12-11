// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"maps"
	"os"
	"strconv"
	"strings"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// The OpenTofu functions that render a template.
const (
	funcTemplatefile   = "templatefile"
	funcTemplatestring = "templatestring"
)

// templateDepthEnv sets how deep templates may call templatefile, as in
// OpenTofu.
const templateDepthEnv = "TF_TEMPLATE_RECURSION_DEPTH"

// defaultTemplateDepth is how deep templates may call templatefile, unless
// templateDepthEnv sets it.
const defaultTemplateDepth = 1024

// rendersTemplate tells if the function renders a template. A template can
// read files of its own.
func rendersTemplate(name string) bool {
	switch strings.TrimPrefix(name, corePrefix) {
	case funcTemplatefile, funcTemplatestring:
		return true
	}
	return false
}

// templateFuncs returns the functions that a template is rendered with, at
// the given depth of templates. They are the OpenTofu functions, with the
// files that they read recorded, as in the configuration itself. OpenTofu
// renders a template with its own functions, so the reads of a template
// would not be recorded otherwise.
func (s *scope) templateFuncs(tofu map[string]function.Function, depth int) map[string]function.Function {
	funcs := maps.Clone(tofu)
	for _, name := range tofuReadFuncs {
		if name != funcTemplatefile {
			funcs[name] = s.tracked(name, tofu[name])
		}
	}
	funcs[funcTemplatefile] = s.tracked(funcTemplatefile, s.templatefileFunc(tofu, depth))
	funcs[funcTemplatestring] = s.templatestringFunc(tofu, depth)
	funcs[funcTry] = s.tryFunc()
	funcs[corePrefix+funcTry] = funcs[funcTry]
	funcs[funcPathexpand] = s.pathexpandFunc()
	return funcs
}

// templatefileFunc returns the function templatefile, which renders the
// template in a file.
func (s *scope) templatefileFunc(tofu map[string]function.Function, depth int) function.Function {
	return function.New(&function.Spec{
		Params: []function.Parameter{
			{Name: "path", Type: cty.String, AllowMarked: true},
			{Name: "vars", Type: cty.DynamicPseudoType, AllowUnknown: true, AllowDynamicType: true, AllowMarked: true},
		},
		Type: function.StaticReturnType(cty.DynamicPseudoType),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			maxDepth, err := s.templateMaxDepth()
			if err != nil {
				return cty.DynamicVal, err
			}
			if depth > maxDepth {
				return cty.DynamicVal, errors.E("templatefile calls itself more than %d times", maxDepth)
			}
			pathArg, _ := args[0].Unmark()
			path := s.readPath(funcTemplatefile, pathArg.AsString())
			content, err := os.ReadFile(path)
			if err != nil {
				return cty.DynamicVal, errors.E(err, "reading the template")
			}
			return s.renderTemplate(string(content), path, args[1], tofu, depth)
		},
	})
}

// templatestringFunc returns the function templatestring, which renders the
// template in a string.
func (s *scope) templatestringFunc(tofu map[string]function.Function, depth int) function.Function {
	return function.New(&function.Spec{
		Params: []function.Parameter{
			{Name: "data", Type: cty.String, AllowUnknown: true, AllowMarked: true},
			{Name: "vars", Type: cty.DynamicPseudoType, AllowUnknown: true, AllowDynamicType: true, AllowMarked: true},
		},
		Type: function.StaticReturnType(cty.DynamicPseudoType),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			data, _ := args[0].Unmark()
			if !data.IsKnown() {
				// The template, and so the files that it reads, are not
				// known.
				s.run.unknownReads++
				return cty.DynamicVal, nil
			}
			return s.renderTemplate(data.AsString(), "<templatestring>", args[1], tofu, depth)
		},
	})
}

// renderTemplate renders the template with the variables in vars, as
// OpenTofu does. If vars is not known, the template is rendered with
// variables that are not known, so that the files that it reads with known
// paths are still recorded.
func (s *scope) renderTemplate(
	content, filename string, vars cty.Value, tofu map[string]function.Function, depth int,
) (cty.Value, error) {
	expr, diags := hclsyntax.ParseTemplate([]byte(content), filename, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		return cty.DynamicVal, diags
	}

	vars, _ = vars.UnmarkDeep()
	variables := map[string]cty.Value{}
	switch {
	case !vars.IsKnown():
		for _, traversal := range expr.Variables() {
			variables[traversal.RootName()] = cty.DynamicVal
		}
	case vars.Type().IsMapType() || vars.Type().IsObjectType():
		if !vars.IsNull() {
			variables = vars.AsValueMap()
		}
	default:
		return cty.DynamicVal, function.NewArgErrorf(1, "invalid vars value: must be a map")
	}
	for _, traversal := range expr.Variables() {
		if _, ok := variables[traversal.RootName()]; !ok {
			return cty.DynamicVal, function.NewArgErrorf(1, "vars map does not contain key %q", traversal.RootName())
		}
	}

	ctx := &hcl.EvalContext{
		Variables: variables,
		Functions: s.templateFuncs(tofu, depth+1),
	}
	val, diags := expr.Value(ctx)
	if !val.IsWhollyKnown() && skipsLoopReads(expr, ctx) {
		// The files that a loop reads are not known.
		s.run.unknownReads++
	}
	if diags.HasErrors() {
		return cty.DynamicVal, diags
	}
	return val, nil
}

// skipsLoopReads tells if a loop of the template, whose value is not wholly
// known, may not have called the functions in it that read files. A loop,
// a for directive or a for expression, does not run over a collection that
// is not known, nor for an element whose condition is not known. As for a
// for expression in the configuration, a loop with a condition or with a
// loop inside it that reads files is taken as skipped if a part of the value
// of the template is not known.
func skipsLoopReads(expr hclsyntax.Expression, ctx *hcl.EvalContext) bool {
	w := &loopWalker{ctx: ctx}
	_ = hclsyntax.Walk(expr, w)
	return w.skipped
}

// loopWalker finds the outermost loops of a template that read files, and
// tells if they may have been skipped.
type loopWalker struct {
	ctx *hcl.EvalContext

	// depth is the number of loops around the node that is visited.
	depth   int
	skipped bool
}

// Enter implements hclsyntax.Walker.
func (w *loopWalker) Enter(node hclsyntax.Node) hcl.Diagnostics {
	loop, ok := node.(*hclsyntax.ForExpr)
	if !ok {
		return nil
	}
	w.depth++
	if w.depth > 1 || w.skipped {
		return nil
	}
	reads, nested := loopReads(loop)
	switch {
	case !reads:
	case nested || loop.CondExpr != nil:
		w.skipped = true
	default:
		// The collection of the outermost loop is in the scope of the
		// template.
		coll, _ := loop.CollExpr.Value(w.ctx)
		w.skipped = !coll.IsKnown()
	}
	return nil
}

// Exit implements hclsyntax.Walker.
func (w *loopWalker) Exit(node hclsyntax.Node) hcl.Diagnostics {
	if _, ok := node.(*hclsyntax.ForExpr); ok {
		w.depth--
	}
	return nil
}

// loopReads tells if the body of the loop calls a function that reads
// files, and if such a call is in the body of a loop inside of it. The
// collection of a loop is evaluated even if the loop is skipped.
func loopReads(loop *hclsyntax.ForExpr) (reads, nested bool) {
	for _, body := range loopBody(loop) {
		reads = reads || readsFiles(body)
		_ = hclsyntax.VisitAll(body, func(node hclsyntax.Node) hcl.Diagnostics {
			if inner, ok := node.(*hclsyntax.ForExpr); ok {
				for _, innerBody := range loopBody(inner) {
					nested = nested || readsFiles(innerBody)
				}
			}
			return nil
		})
	}
	return reads, nested
}

// loopBody returns the expressions of the loop that are evaluated for each
// element of its collection.
func loopBody(loop *hclsyntax.ForExpr) []hclsyntax.Expression {
	var body []hclsyntax.Expression
	for _, expr := range []hclsyntax.Expression{loop.KeyExpr, loop.ValExpr, loop.CondExpr} {
		if expr != nil {
			body = append(body, expr)
		}
	}
	return body
}

// templateMaxDepth returns how deep templates may call templatefile.
func (s *scope) templateMaxDepth() (int, error) {
	val, _ := s.run.lookupEnv(templateDepthEnv)
	if val == "" {
		return defaultTemplateDepth, nil
	}
	depth, err := strconv.Atoi(val)
	if err != nil {
		return 0, errors.E(err, "%s is not a number", templateDepthEnv)
	}
	return depth, nil
}
