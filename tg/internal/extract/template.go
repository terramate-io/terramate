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
	"github.com/zclconf/go-cty/cty/convert"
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
	for name, retType := range unsupportedTofuFuncs {
		funcs[name] = s.unsupportedFunc(name, retType)
		funcs[corePrefix+name] = funcs[name]
	}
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

// skipsLoopReads tells if a loop in expr, a for directive or a for
// expression, skipped an element of its collection, so that the functions
// in it that read files may not have been called. A loop runs over its
// collection only if it is known, and takes an element only if its
// condition and its key are known. The loops are evaluated again in ctx, as
// HCL evaluates them, for the elements that their collections have.
func skipsLoopReads(expr hclsyntax.Expression, ctx *hcl.EvalContext) bool {
	return innerLoopsSkip(expr, ctx)
}

// loopSkips tells if the loop, or a loop in it, skips an element whose
// evaluation calls a function that reads files. A loop in the collection,
// a condition or a key of the loop counts, at any depth.
func loopSkips(loop *hclsyntax.ForExpr, ctx *hcl.EvalContext) bool {
	// The collection is evaluated whatever the loop does with it.
	if innerLoopsSkip(loop.CollExpr, ctx) {
		return true
	}
	if !loopReads(loop) {
		return false
	}
	coll, diags := loop.CollExpr.Value(ctx)
	if diags.HasErrors() {
		// The loop fails, and the failure tells.
		return false
	}
	if !coll.IsKnown() {
		return true
	}
	coll, _ = coll.Unmark()
	if coll.IsNull() || !coll.CanIterateElements() {
		return false
	}
	for it := coll.ElementIterator(); it.Next(); {
		key, val := it.Element()
		elem := ctx.NewChild()
		elem.Variables = map[string]cty.Value{loop.ValVar: val}
		if loop.KeyVar != "" {
			elem.Variables[loop.KeyVar] = key
		}
		if loop.CondExpr != nil {
			if innerLoopsSkip(loop.CondExpr, elem) {
				return true
			}
			cond, diags := loop.CondExpr.Value(elem)
			if diags.HasErrors() {
				return false
			}
			if !cond.IsKnown() {
				return true
			}
			cond, _ = cond.Unmark()
			cond, err := convert.Convert(cond, cty.Bool)
			if err != nil || cond.IsNull() {
				return false
			}
			if cond.False() {
				continue
			}
		}
		if loop.KeyExpr != nil {
			key, diags := loop.KeyExpr.Value(elem)
			if !diags.HasErrors() && !key.IsKnown() {
				return true
			}
		}
		for _, body := range []hclsyntax.Expression{loop.KeyExpr, loop.ValExpr} {
			if innerLoopsSkip(body, elem) {
				return true
			}
		}
	}
	return false
}

// innerLoopsSkip tells if a loop in expr skips an element whose evaluation
// calls a function that reads files, as loopSkips does.
func innerLoopsSkip(expr hclsyntax.Expression, ctx *hcl.EvalContext) bool {
	if expr == nil {
		return false
	}
	for _, loop := range outerLoops(expr) {
		if loopSkips(loop, ctx) {
			return true
		}
	}
	return false
}

// outerLoops returns the loops in expr that are in no other loop of expr.
// expr itself is one if it is a loop.
func outerLoops(expr hclsyntax.Expression) []*hclsyntax.ForExpr {
	w := &loopWalker{}
	_ = hclsyntax.Walk(expr, w)
	return w.loops
}

// loopWalker finds the outermost loops of an expression.
type loopWalker struct {
	// depth is the number of loops around the node that is visited.
	depth int
	loops []*hclsyntax.ForExpr
}

// Enter implements hclsyntax.Walker.
func (w *loopWalker) Enter(node hclsyntax.Node) hcl.Diagnostics {
	loop, ok := node.(*hclsyntax.ForExpr)
	if !ok {
		return nil
	}
	if w.depth == 0 {
		w.loops = append(w.loops, loop)
	}
	w.depth++
	return nil
}

// Exit implements hclsyntax.Walker.
func (w *loopWalker) Exit(node hclsyntax.Node) hcl.Diagnostics {
	if _, ok := node.(*hclsyntax.ForExpr); ok {
		w.depth--
	}
	return nil
}

// loopReads tells if the body of the loop, or of a loop in it, calls a
// function that reads files. The collection of a loop is evaluated even if
// the loop skips its elements.
func loopReads(loop *hclsyntax.ForExpr) bool {
	for _, body := range []hclsyntax.Expression{loop.KeyExpr, loop.ValExpr, loop.CondExpr} {
		if body != nil && readsFiles(body) {
			return true
		}
	}
	return false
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
