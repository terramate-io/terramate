// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"strings"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// readSlice returns the part of root that the given calls of reading
// functions in it depend on: the calls themselves, and the parts of root
// that decide if and for which values of the variables of the for
// expressions around them they are called. These are the collections,
// conditions and keys of the for expressions, the arguments of try before
// the call, and the argument that a function call expands. The other parts
// of root are values that are not known, so evaluating the slice makes only
// the calls to AWS that the reads need. The slice is a new expression, root is
// not changed.
func readSlice(root hclsyntax.Expression, calls []*hclsyntax.FunctionCallExpr) hclsyntax.Expression {
	sl := &slicer{
		calls:  map[hclsyntax.Expression]struct{}{},
		onPath: map[hclsyntax.Expression]struct{}{},
	}
	for _, call := range calls {
		sl.calls[call] = struct{}{}
	}
	_ = hclsyntax.Walk(root, &pathWalker{slicer: sl})
	return sl.slice(root)
}

// slicer builds the slice of an expression for calls of reading functions.
type slicer struct {
	// calls are the calls of reading functions that the slice is for.
	calls map[hclsyntax.Expression]struct{}

	// onPath are the expressions that hold one of the calls, the calls
	// included.
	onPath map[hclsyntax.Expression]struct{}
}

func (sl *slicer) isOnPath(expr hclsyntax.Expression) bool {
	if expr == nil {
		return false
	}
	_, ok := sl.onPath[expr]
	return ok
}

// slice returns the slice of expr, whose value does not matter: only the
// calls that it holds do. An expression whose value matters is kept as it
// is.
func (sl *slicer) slice(expr hclsyntax.Expression) hclsyntax.Expression {
	if expr == nil {
		return nil
	}
	if _, ok := sl.calls[expr]; ok {
		return expr
	}
	if !sl.isOnPath(expr) {
		return unknownExpr(expr)
	}
	switch expr := expr.(type) {
	case *hclsyntax.ForExpr:
		return sl.sliceFor(expr)
	case *hclsyntax.FunctionCallExpr:
		return sl.sliceCall(expr)
	case *hclsyntax.ConditionalExpr:
		// Both results are evaluated, whatever the condition is.
		c := *expr
		c.Condition = sl.slice(expr.Condition)
		c.TrueResult = sl.slice(expr.TrueResult)
		c.FalseResult = sl.slice(expr.FalseResult)
		return &c
	case *hclsyntax.BinaryOpExpr:
		c := *expr
		c.LHS = sl.slice(expr.LHS)
		c.RHS = sl.slice(expr.RHS)
		return &c
	case *hclsyntax.UnaryOpExpr:
		c := *expr
		c.Val = sl.slice(expr.Val)
		return &c
	case *hclsyntax.ParenthesesExpr:
		c := *expr
		c.Expression = sl.slice(expr.Expression)
		return &c
	case *hclsyntax.IndexExpr:
		c := *expr
		c.Collection = sl.slice(expr.Collection)
		c.Key = sl.slice(expr.Key)
		return &c
	case *hclsyntax.RelativeTraversalExpr:
		c := *expr
		c.Source = sl.slice(expr.Source)
		return &c
	case *hclsyntax.SplatExpr:
		c := *expr
		c.Source = sl.slice(expr.Source)
		return &c
	case *hclsyntax.TupleConsExpr:
		c := *expr
		c.Exprs = nil
		for _, elem := range expr.Exprs {
			if sl.isOnPath(elem) {
				c.Exprs = append(c.Exprs, sl.slice(elem))
			}
		}
		return &c
	case *hclsyntax.ObjectConsExpr:
		// The values are evaluated, whatever the keys are.
		c := *expr
		c.Items = nil
		for _, item := range expr.Items {
			if sl.isOnPath(item.KeyExpr) || sl.isOnPath(item.ValueExpr) {
				c.Items = append(c.Items, hclsyntax.ObjectConsItem{
					KeyExpr:   sl.slice(item.KeyExpr),
					ValueExpr: sl.slice(item.ValueExpr),
				})
			}
		}
		return &c
	case *hclsyntax.ObjectConsKeyExpr:
		c := *expr
		c.Wrapped = sl.slice(expr.Wrapped)
		return &c
	case *hclsyntax.TemplateExpr:
		c := *expr
		c.Parts = nil
		for _, part := range expr.Parts {
			if sl.isOnPath(part) {
				c.Parts = append(c.Parts, sl.slice(part))
			}
		}
		return &c
	case *hclsyntax.TemplateWrapExpr:
		c := *expr
		c.Wrapped = sl.slice(expr.Wrapped)
		return &c
	case *hclsyntax.TemplateJoinExpr:
		c := *expr
		c.Tuple = sl.slice(expr.Tuple)
		return &c
	}
	// An expression that is not known here is kept as it is.
	return expr
}

// sliceFor returns the slice of the for expression loop. The collection
// decides for which elements the condition, the key and the value are
// evaluated, the condition decides it for the key and the value, and the
// key for the value. So they are kept as they are for the parts that the
// calls are in.
func (sl *slicer) sliceFor(loop *hclsyntax.ForExpr) hclsyntax.Expression {
	condOn := sl.isOnPath(loop.CondExpr)
	keyOn := sl.isOnPath(loop.KeyExpr)
	valOn := sl.isOnPath(loop.ValExpr)

	c := *loop
	if condOn || keyOn || valOn {
		c.CollExpr = loop.CollExpr
	} else {
		c.CollExpr = sl.slice(loop.CollExpr)
	}
	switch {
	case keyOn || valOn:
		c.CondExpr = loop.CondExpr
	case condOn:
		c.CondExpr = sl.slice(loop.CondExpr)
	default:
		c.CondExpr = nil
	}
	switch {
	case loop.KeyExpr == nil:
	case valOn || condOn:
		// An element whose key is not known is skipped, so the key is
		// kept for a call in the condition too, which would otherwise
		// count as skipped.
		c.KeyExpr = loop.KeyExpr
	default:
		c.KeyExpr = sl.slice(loop.KeyExpr)
	}
	c.ValExpr = sl.slice(loop.ValExpr)
	return &c
}

// sliceCall returns the slice of the call of a function that is not one of
// the calls of reading functions, but holds one in its arguments.
func (sl *slicer) sliceCall(call *hclsyntax.FunctionCallExpr) hclsyntax.Expression {
	c := *call
	c.Args = make([]hclsyntax.Expression, len(call.Args))
	last := -1
	for i, arg := range call.Args {
		if sl.isOnPath(arg) {
			last = i
		}
	}
	isTry := strings.TrimPrefix(call.Name, corePrefix) == funcTry
	for i, arg := range call.Args {
		switch {
		case isTry && i < last:
			// try evaluates an argument only if the ones before it fail.
			c.Args[i] = arg
		case call.ExpandFinal && i == len(call.Args)-1 && i != last:
			// The other arguments are only evaluated if the one that is
			// expanded is known.
			c.Args[i] = arg
		case isTry && i > last:
			c.Args[i] = unknownExpr(arg)
		default:
			c.Args[i] = sl.slice(arg)
		}
	}
	return &c
}

// unknownExpr returns an expression in place of expr whose value is not
// known.
func unknownExpr(expr hclsyntax.Expression) hclsyntax.Expression {
	return &hclsyntax.LiteralValueExpr{Val: cty.DynamicVal, SrcRange: expr.Range()}
}

// pathWalker finds the nodes that hold the calls of a slicer.
type pathWalker struct {
	slicer *slicer

	// stack are the expressions around the node that is visited, and the
	// node, if it is one.
	stack []hclsyntax.Expression
}

// Enter implements hclsyntax.Walker.
func (w *pathWalker) Enter(node hclsyntax.Node) hcl.Diagnostics {
	// A node that is no expression, like the scope of the variables of a
	// for expression, wraps one that is visited next.
	expr, _ := node.(hclsyntax.Expression)
	w.stack = append(w.stack, expr)
	if expr == nil {
		return nil
	}
	if _, ok := w.slicer.calls[expr]; ok {
		for _, e := range w.stack {
			if e != nil {
				w.slicer.onPath[e] = struct{}{}
			}
		}
	}
	return nil
}

// Exit implements hclsyntax.Walker.
func (w *pathWalker) Exit(hclsyntax.Node) hcl.Diagnostics {
	w.stack = w.stack[:len(w.stack)-1]
	return nil
}
