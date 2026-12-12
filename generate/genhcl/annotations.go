// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package genhcl

import (
	"bytes"
	"regexp"
	"slices"
	"sort"
	"strings"

	hhcl "github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"

	"github.com/terramate-io/terramate/hcl"
	"github.com/terramate-io/terramate/hcl/ast"
	"github.com/terramate-io/terramate/hcl/info"
)

var (
	// blockScoped matches the annotations that apply to the block that contains
	// them. All others apply to the element on the same or on the next line.
	blockScoped = regexp.MustCompile(`\b(?:checkov|bridgecrew|cortex):skip=`)

	// nextLineOnly matches the annotations that must be directly above their
	// element, with no other annotation in between.
	nextLineOnly = regexp.MustCompile(`tflint-ignore: `)
)

// annotations places the linter annotations of a generate_hcl.content block in
// the generated code.
//
// The generated code has a different layout than the content block: attributes
// are sorted and lists are split into multiple lines. An annotation thus always
// gets its own line above the element it belongs to, where all linters find it.
type annotations struct {
	tokens hclsyntax.Tokens
	// done are the annotations that were placed or that have nothing to be
	// placed at, by the position of their first byte.
	done map[int]bool
}

// UnplacedAnnotation is a linter annotation of a generate_hcl.content block that
// is missing in the generated code.
type UnplacedAnnotation struct {
	Range info.Range
	Text  string
}

func newAnnotations(tokens hclsyntax.Tokens) *annotations {
	return &annotations{tokens: tokens, done: make(map[int]bool, len(tokens))}
}

// unplaced returns the annotations that are missing in the generated code. It
// must be called after all of the code is generated.
func (a *annotations) unplaced(rootdir string, origin info.Range) []UnplacedAnnotation {
	var res []UnplacedAnnotation
	for _, t := range a.tokens {
		if a.done[t.Range.Start.Byte] {
			continue
		}
		rng := t.Range
		rng.Filename = origin.HostPath()
		res = append(res, UnplacedAnnotation{
			Range: info.NewRange(rootdir, rng),
			Text:  strings.TrimSpace(string(t.Bytes)),
		})
	}
	return res
}

// skip marks the annotations of a block that is not generated, which are the
// ones it owns and all that are inside of it.
func (a *annotations) skip(block *hclsyntax.Block, owned hclsyntax.Tokens) {
	for _, t := range owned {
		a.done[t.Range.Start.Byte] = true
	}
	for _, t := range a.tokens {
		if contains(block.Range(), t) {
			a.done[t.Range.Start.Byte] = true
		}
	}
}

// element is a part of the source that annotations can belong to, which is an
// attribute, a block, or an item of an object or a list.
type element struct {
	hhcl.Range
	isBlock bool
}

// insideOf returns the annotations inside of a block. The ones on the line that
// the block starts at belong to the block itself, unless they are block scoped.
func (a *annotations) insideOf(block *hclsyntax.Block) hclsyntax.Tokens {
	body := block.Body.SrcRange
	return a.within(body, func(t hclsyntax.Token) bool {
		return t.Range.Start.Line > body.Start.Line || blockScoped.Match(t.Bytes)
	})
}

// ofDynamicBlock returns the annotations of a tm_dynamic block that belong to
// the blocks it generates: the ones that go above of a generated block, and the
// ones that go inside. Not included are the annotations in the values of its
// attributes and in its content block, which belong to the generated elements.
func (a *annotations) ofDynamicBlock(block *hclsyntax.Block) (above, inside hclsyntax.Tokens) {
	var elements []element
	for _, attr := range block.Body.Attributes {
		elements = append(elements, element{Range: attr.Range()})
	}
	for _, content := range block.Body.Blocks {
		elements = append(elements, element{Range: content.Range(), isBlock: true})
	}
	owned, all := attach(a.insideOf(block), elements)
	for _, tokens := range owned {
		all = append(all, tokens...)
	}
	slices.SortFunc(all, func(x, y hclsyntax.Token) int {
		return x.Range.Start.Byte - y.Range.Start.Byte
	})
	for _, t := range all {
		if blockScoped.Match(t.Bytes) {
			inside = append(inside, t)
		} else {
			above = append(above, t)
		}
	}
	return above, inside
}

func (a *annotations) within(rng hhcl.Range, accept func(hclsyntax.Token) bool) hclsyntax.Tokens {
	var tokens hclsyntax.Tokens
	for _, t := range a.tokens {
		if contains(rng, t) && accept(t) {
			tokens = append(tokens, t)
		}
	}
	return tokens
}

// attach returns the annotations that belong to each of the elements, and the
// ones that belong to none because no element comes after them.
func attach(tokens hclsyntax.Tokens, elements []element) ([]hclsyntax.Tokens, hclsyntax.Tokens) {
	owned := make([]hclsyntax.Tokens, len(elements))
	if len(tokens) == 0 {
		return owned, nil
	}

	order := make([]int, len(elements))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool {
		return elements[order[i]].Start.Byte < elements[order[j]].Start.Byte
	})

	var rest hclsyntax.Tokens
	for _, t := range tokens {
		// next is the first element that ends after the annotation.
		next := sort.Search(len(order), func(i int) bool {
			return elements[order[i]].End.Byte > t.Range.Start.Byte
		})

		if next < len(order) && contains(elements[order[next]].Range, t) {
			elem := elements[order[next]]
			belongsInside := t.Range.Start.Line > elem.Start.Line ||
				elem.isBlock && blockScoped.Match(t.Bytes)
			if !belongsInside {
				owned[order[next]] = append(owned[order[next]], t)
			}
			continue
		}

		if next > 0 {
			prev := elements[order[next-1]]
			// A heredoc ends at the first column of the line that follows it.
			if prev.End.Line == t.Range.Start.Line && prev.End.Column > 1 {
				owned[order[next-1]] = append(owned[order[next-1]], t)
				continue
			}
		}

		if next < len(order) {
			owned[order[next]] = append(owned[order[next]], t)
		} else {
			rest = append(rest, t)
		}
	}
	return owned, rest
}

func contains(rng hhcl.Range, t hclsyntax.Token) bool {
	return t.Range.Start.Byte >= rng.Start.Byte && t.Range.Start.Byte < rng.End.Byte
}

// place returns the tokens to write the annotations to the generated code.
func (a *annotations) place(tokens hclsyntax.Tokens) hclwrite.Tokens {
	sorted := slices.Clone(tokens)
	slices.SortStableFunc(sorted, func(x, y hclsyntax.Token) int {
		return boolToInt(nextLineOnly.Match(x.Bytes)) - boolToInt(nextLineOnly.Match(y.Bytes))
	})

	var placed hclwrite.Tokens
	for _, t := range sorted {
		a.done[t.Range.Start.Byte] = true

		// Only the comments that start with # or // include the newline.
		line := append(bytes.TrimRight(bytes.Clone(t.Bytes), "\r\n"), '\n')
		placed = append(placed, &hclwrite.Token{Type: hclsyntax.TokenComment, Bytes: line})
	}
	return placed
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// tokensForExpr returns the tokens of an expression that was evaluated from
// orig, with the annotations inside of orig placed.
//
// The ownerLine is the line where the element that contains the expression
// starts. The annotations of this line belong to the element.
//
// Evaluation replaces an expression by its value if everything in it is known,
// in which case objects are sorted by key. That is why both expressions are
// visited side by side, matching object items by key and list items by index.
// Annotations in an expression that has no counterpart, like the arguments of a
// tm_ function, can't be placed.
func (a *annotations) tokensForExpr(orig, evaluated hhcl.Expression, ownerLine int, eval hcl.Evaluator) hclwrite.Tokens {
	tokens := a.within(orig.Range(), func(t hclsyntax.Token) bool {
		return t.Range.Start.Line > ownerLine
	})
	if len(tokens) == 0 {
		return tokensWithoutEOF(evaluated)
	}

	switch orig := orig.(type) {
	case *hclsyntax.ParenthesesExpr:
		switch evaluated := evaluated.(type) {
		case *hclsyntax.ParenthesesExpr:
			res := hclwrite.Tokens{newToken(hclsyntax.TokenOParen, "(")}
			res = append(res, a.tokensForExpr(orig.Expression, evaluated.Expression, ownerLine, eval)...)
			return append(res, newToken(hclsyntax.TokenCParen, ")"))
		case *hclsyntax.LiteralValueExpr:
			return a.tokensForExpr(orig.Expression, evaluated, ownerLine, eval)
		}

	case *hclsyntax.FunctionCallExpr:
		if evaluated, ok := evaluated.(*hclsyntax.FunctionCallExpr); ok {
			return a.tokensForFuncall(orig, evaluated, ownerLine, eval)
		}

	case *hclsyntax.TupleConsExpr:
		if items, ok := tupleItems(evaluated); ok && len(items) == len(orig.Exprs) {
			return a.tokensForTuple(orig, items, tokens, eval)
		}

	case *hclsyntax.ObjectConsExpr:
		if items, ok := objectItems(orig, evaluated, eval); ok {
			return a.tokensForObject(orig, items, tokens, eval)
		}
	}
	return tokensWithoutEOF(evaluated)
}

func (a *annotations) tokensForFuncall(orig, evaluated *hclsyntax.FunctionCallExpr, ownerLine int, eval hcl.Evaluator) hclwrite.Tokens {
	res := hclwrite.Tokens{
		newToken(hclsyntax.TokenIdent, evaluated.Name),
		newToken(hclsyntax.TokenOParen, "("),
	}
	for i, arg := range evaluated.Args {
		if i > 0 {
			res = append(res, newToken(hclsyntax.TokenComma, ","))
		}
		res = append(res, a.tokensForExpr(orig.Args[i], arg, ownerLine, eval)...)
	}
	if evaluated.ExpandFinal {
		res = append(res, newToken(hclsyntax.TokenEllipsis, "..."))
	}
	return append(res, newToken(hclsyntax.TokenCParen, ")"))
}

func (a *annotations) tokensForTuple(orig *hclsyntax.TupleConsExpr, items []hhcl.Expression, tokens hclsyntax.Tokens, eval hcl.Evaluator) hclwrite.Tokens {
	elements := make([]element, len(orig.Exprs))
	for i, expr := range orig.Exprs {
		elements[i] = element{Range: expr.Range()}
	}
	owned, rest := attach(tokens, elements)

	res := hclwrite.Tokens{newToken(hclsyntax.TokenOBrack, "["), newToken(hclsyntax.TokenNewline, "\n")}
	for i, item := range items {
		res = append(res, a.place(owned[i])...)
		res = append(res, a.tokensForExpr(orig.Exprs[i], item, elements[i].Start.Line, eval)...)
		res = append(res, newToken(hclsyntax.TokenComma, ","), newToken(hclsyntax.TokenNewline, "\n"))
	}
	res = append(res, a.place(rest)...)
	return append(res, newToken(hclsyntax.TokenCBrack, "]"))
}

func (a *annotations) tokensForObject(orig *hclsyntax.ObjectConsExpr, items []objectItem, tokens hclsyntax.Tokens, eval hcl.Evaluator) hclwrite.Tokens {
	elements := objectElements(orig)
	owned, rest := attach(tokens, elements)

	res := hclwrite.Tokens{newToken(hclsyntax.TokenOBrace, "{"), newToken(hclsyntax.TokenNewline, "\n")}
	for _, item := range items {
		res = append(res, a.place(owned[item.origin])...)
		res = append(res, item.key...)
		res = append(res, newToken(hclsyntax.TokenEqual, "="))
		res = append(res, a.tokensForExpr(
			orig.Items[item.origin].ValueExpr, item.value, elements[item.origin].Start.Line, eval,
		)...)
		res = append(res, newToken(hclsyntax.TokenNewline, "\n"))
	}
	res = append(res, a.place(rest)...)
	return append(res, newToken(hclsyntax.TokenCBrace, "}"))
}

// dynamicAttributes places the annotations inside of the tm_dynamic.attributes
// object.
type dynamicAttributes struct {
	notes *annotations
	eval  hcl.Evaluator

	items    []hclsyntax.ObjectConsItem
	elements []element
	origins  map[string]int
	owned    []hclsyntax.Tokens
	rest     hclsyntax.Tokens
}

func (a *annotations) ofDynamicAttributes(attr *hclsyntax.Attribute, eval hcl.Evaluator) dynamicAttributes {
	res := dynamicAttributes{notes: a, eval: eval}
	tokens := a.within(attr.Expr.Range(), func(t hclsyntax.Token) bool {
		return t.Range.Start.Line > attr.SrcRange.Start.Line
	})
	obj, ok := attr.Expr.(*hclsyntax.ObjectConsExpr)
	if !ok || len(tokens) == 0 {
		return res
	}
	res.items = obj.Items
	res.elements = objectElements(obj)
	res.origins = objectKeys(obj, eval)
	res.owned, res.rest = attach(tokens, res.elements)
	return res
}

// tokensForItem returns the annotations that go above of the item with the given
// key, and the tokens of its evaluated value.
func (d dynamicAttributes) tokensForItem(key string, evaluated hhcl.Expression) (above, value hclwrite.Tokens) {
	i, ok := d.origins[key]
	if !ok {
		return nil, tokensWithoutEOF(evaluated)
	}
	return d.notes.place(d.owned[i]),
		d.notes.tokensForExpr(d.items[i].ValueExpr, evaluated, d.elements[i].Start.Line, d.eval)
}

func objectElements(obj *hclsyntax.ObjectConsExpr) []element {
	elements := make([]element, len(obj.Items))
	for i, item := range obj.Items {
		elements[i] = element{Range: hhcl.RangeBetween(item.KeyExpr.Range(), item.ValueExpr.Range())}
	}
	return elements
}

// tupleItems returns the items of an evaluated tuple.
func tupleItems(evaluated hhcl.Expression) ([]hhcl.Expression, bool) {
	var items []hhcl.Expression
	switch evaluated := evaluated.(type) {
	case *hclsyntax.TupleConsExpr:
		for _, item := range evaluated.Exprs {
			items = append(items, item)
		}
		return items, true
	case *hclsyntax.LiteralValueExpr:
		if !evaluated.Val.Type().IsTupleType() {
			return nil, false
		}
		for it := evaluated.Val.ElementIterator(); it.Next(); {
			_, val := it.Element()
			items = append(items, &hclsyntax.LiteralValueExpr{Val: val})
		}
		return items, true
	}
	return nil, false
}

// objectItem is an item of an evaluated object.
type objectItem struct {
	key    hclwrite.Tokens
	value  hhcl.Expression
	origin int // index of the item in the original object
}

// objectItems returns the items of an object that was evaluated from orig, in
// the order they are generated.
func objectItems(orig *hclsyntax.ObjectConsExpr, evaluated hhcl.Expression, eval hcl.Evaluator) ([]objectItem, bool) {
	var items []objectItem
	switch evaluated := evaluated.(type) {
	case *hclsyntax.ObjectConsExpr:
		for i, item := range evaluated.Items {
			items = append(items, objectItem{
				key:    tokensWithoutEOF(item.KeyExpr),
				value:  item.ValueExpr,
				origin: i,
			})
		}
		return items, true
	case *hclsyntax.LiteralValueExpr:
		if !evaluated.Val.Type().IsObjectType() {
			return nil, false
		}
		origins := objectKeys(orig, eval)
		for it := evaluated.Val.ElementIterator(); it.Next(); {
			key, val := it.Element()
			origin, ok := origins[key.AsString()]
			if !ok {
				return nil, false
			}
			keyTokens := ast.TokensForValue(key)
			if hclsyntax.ValidIdentifier(key.AsString()) {
				keyTokens = hclwrite.Tokens{newToken(hclsyntax.TokenIdent, key.AsString())}
			}
			items = append(items, objectItem{
				key:    keyTokens,
				value:  &hclsyntax.LiteralValueExpr{Val: val},
				origin: origin,
			})
		}
		return items, true
	}
	return nil, false
}

// objectKeys maps the keys of an object to the index of their item. If a key is
// duplicated then the last one wins, as in the evaluation of the object.
func objectKeys(obj *hclsyntax.ObjectConsExpr, eval hcl.Evaluator) map[string]int {
	keys := make(map[string]int, len(obj.Items))
	for i, item := range obj.Items {
		key, err := eval.Eval(item.KeyExpr)
		if err != nil {
			continue
		}
		key, err = convert.Convert(key, cty.String)
		if err != nil || key.IsNull() || !key.IsKnown() {
			continue
		}
		keys[key.AsString()] = i
	}
	return keys
}

func tokensWithoutEOF(expr hhcl.Expression) hclwrite.Tokens {
	tokens := ast.TokensForExpression(expr)
	return tokens[:len(tokens)-1]
}

func newToken(typ hclsyntax.TokenType, text string) *hclwrite.Token {
	return &hclwrite.Token{Type: typ, Bytes: []byte(text)}
}
