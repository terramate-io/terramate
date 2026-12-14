// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package genhcl

import (
	"cmp"
	"maps"
	"regexp"
	"slices"
	"strings"

	hhcl "github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"

	"github.com/terramate-io/terramate/hcl"
	"github.com/terramate-io/terramate/hcl/ast"
	"github.com/terramate-io/terramate/hcl/fmt"
	"github.com/terramate-io/terramate/hcl/info"
)

// annotations places the linter annotations of a generate_hcl.content block in
// the generated code.
//
// The generated code has a different layout than the content block: attributes
// are sorted, and lists, objects and blocks are split into multiple lines. An
// annotation is thus placed above the elements that start at the line it applies
// to. An element is an attribute, a block, an item of an object or of a list, or
// an argument of a function.
type annotations struct {
	all    []hcl.LinterAnnotation         // in source order
	byLine map[int][]hcl.LinterAnnotation // by the line they apply to

	// The following sets have the position of the first byte of an annotation.

	// done are the annotations that were placed or that belong to code that is
	// not generated.
	done map[int]bool
	// partial are the annotations that were not placed for all of their lines.
	partial map[int]bool
	// ignored are the annotations that Checkov ignores in the source.
	ignored map[int]bool

	// value is the state of the element whose value is being generated.
	value valueState
}

// valueState is what is known about the generated value of an element.
type valueState struct {
	// below are the annotations of TFLint for the lines of the value that are
	// below of the first line of the element.
	below []hcl.LinterAnnotation
	// splitLine is the line of the source where the value is split into multiple
	// lines, or zero if it isn't. The source up to this line is generated in the
	// first line of the element.
	splitLine int
}

// UnplacedAnnotation is a linter annotation of a generate_hcl.content block that
// is missing in all or in some lines of the generated code.
type UnplacedAnnotation struct {
	Range info.Range
	Text  string
	// Partial is set if the annotation is in the generated code, but some of the
	// lines it applies to have no place for it.
	Partial bool
}

func newAnnotations(all []hcl.LinterAnnotation, content *hclsyntax.Body) *annotations {
	a := &annotations{
		all:     all,
		byLine:  map[int][]hcl.LinterAnnotation{},
		done:    map[int]bool{},
		partial: map[int]bool{},
		ignored: map[int]bool{},
	}
	if len(all) == 0 {
		return a
	}

	// Checkov only reads the lines between the first and the last one of a
	// top-level block, and only the first annotation of a line. If other ones
	// were placed, then they would start to hide issues.
	ignoredLines := map[int]bool{}
	for _, block := range content.Blocks {
		ignoredLines[block.TypeRange.Start.Line] = true
		ignoredLines[block.CloseBraceRange.End.Line] = true
	}
	for _, annotation := range all {
		a.byLine[annotation.Line] = append(a.byLine[annotation.Line], annotation)
		if annotation.Kind == hcl.CheckovAnnotation {
			line := annotation.Range.Start.Line
			if ignoredLines[line] {
				a.ignored[annotation.Range.Start.Byte] = true
			}
			ignoredLines[line] = true
		}
	}
	return a
}

// within returns the annotations that start in the given range.
func (a *annotations) within(rng hhcl.Range) []hcl.LinterAnnotation {
	search := func(pos int) int {
		i, _ := slices.BinarySearchFunc(a.all, pos, func(annotation hcl.LinterAnnotation, pos int) int {
			return cmp.Compare(annotation.Range.Start.Byte, pos)
		})
		return i
	}
	return a.all[search(rng.Start.Byte):search(rng.End.Byte)]
}

// unplaced returns the annotations that are missing in all or in some lines of
// the generated code. It must be called after all of the code is generated.
func (a *annotations) unplaced(rootdir string, origin info.Range) []UnplacedAnnotation {
	var res []UnplacedAnnotation
	for _, annotation := range a.all {
		partial := a.partial[annotation.Range.Start.Byte]
		if a.done[annotation.Range.Start.Byte] && !partial {
			continue
		}
		rng := annotation.Range
		rng.Filename = origin.HostPath()
		res = append(res, UnplacedAnnotation{
			Range:   info.NewRange(rootdir, rng),
			Text:    annotation.Text,
			Partial: partial,
		})
	}
	return res
}

// skip marks the annotations of source code that is not generated.
func (a *annotations) skip(rng hhcl.Range) {
	for _, annotation := range a.within(rng) {
		a.done[annotation.Range.Start.Byte] = true
	}
	for _, annotation := range a.byLine[rng.Start.Line] {
		a.done[annotation.Range.Start.Byte] = true
	}
}

// above returns the annotations that go above of an element that starts at the
// given line.
//
// The parentLine is the line where the element that contains it starts, or zero
// if there is none. If both start at the same line, then the annotations are
// already above of the parent. This is enough for Trivy, but TFLint only reads
// them for the line of the parent, so its annotations are repeated.
func (a *annotations) above(line, parentLine int) []hcl.LinterAnnotation {
	var res []hcl.LinterAnnotation
	for _, annotation := range a.byLine[line] {
		if appliesBelow(annotation, parentLine) {
			res = append(res, annotation)
		}
	}
	return res
}

// appliesBelow tells if an annotation has to be placed at an element inside of
// the element that starts at the parentLine.
func appliesBelow(annotation hcl.LinterAnnotation, parentLine int) bool {
	switch annotation.Kind {
	case hcl.TFLintAnnotation:
		return true
	case hcl.TrivyAnnotation:
		return annotation.Line != parentLine
	}
	return false
}

// ofBlock returns the annotations that apply to the block with the given body,
// which excludes the ones in its nested blocks. They are grouped by the element
// they go above of, with the remaining ones last.
func (a *annotations) ofBlock(body hhcl.Range, nested []hhcl.Range, elements []hhcl.Range) [][]hcl.LinterAnnotation {
	res := make([][]hcl.LinterAnnotation, len(elements)+1)
	for _, annotation := range a.within(body) {
		isNested := func(rng hhcl.Range) bool { return contains(rng, annotation) }
		if annotation.Kind != hcl.CheckovAnnotation || a.ignored[annotation.Range.Start.Byte] ||
			slices.ContainsFunc(nested, isNested) {
			continue
		}

		next := len(elements)
		for i, elem := range elements {
			if elem.End.Byte > annotation.Range.Start.Byte &&
				(next == len(elements) || elem.Start.Byte < elements[next].Start.Byte) {
				next = i
			}
		}
		res[next] = append(res[next], annotation)
	}
	return res
}

// dynamicBlockAnnotations are the annotations of a tm_dynamic block that belong
// to the blocks it generates.
type dynamicBlockAnnotations struct {
	above  []hcl.LinterAnnotation
	inside []hcl.LinterAnnotation
}

// ofDynamicBlock returns the annotations for the blocks generated by a
// tm_dynamic block. The ones that apply to its attributes, like for_each, or to
// its content block also belong to the generated block, as these elements are not
// part of the generated code.
func (a *annotations) ofDynamicBlock(block *hclsyntax.Block, above []hcl.LinterAnnotation) dynamicBlockAnnotations {
	lines := map[int]bool{}
	for _, attr := range block.Body.Attributes {
		lines[attr.SrcRange.Start.Line] = true
	}
	var nested []hhcl.Range
	for _, content := range block.Body.Blocks {
		lines[content.TypeRange.Start.Line] = true
		nested = append(nested, content.Body.SrcRange)
	}

	res := dynamicBlockAnnotations{above: slices.Clone(above)}
	parentLine := block.TypeRange.Start.Line
	delete(lines, parentLine)
	for _, line := range slices.Sorted(maps.Keys(lines)) {
		res.above = append(res.above, a.above(line, parentLine)...)
	}
	res.inside = a.ofBlock(block.Body.SrcRange, nested, nil)[0]
	return res
}

func contains(rng hhcl.Range, annotation hcl.LinterAnnotation) bool {
	return annotation.Range.Start.Byte >= rng.Start.Byte && annotation.Range.Start.Byte < rng.End.Byte
}

// place returns the tokens to write the annotations to the generated code, each
// with its own line.
//
// The exception are the annotations of an element with an annotation of TFLint.
// They all share one line, because both TFLint and Trivy only read the line above
// of the element.
func (a *annotations) place(list []hcl.LinterAnnotation) hclwrite.Tokens {
	var lines, shared []string
	hasTFLint := false
	for _, annotation := range list {
		a.done[annotation.Range.Start.Byte] = true

		if annotation.Kind == hcl.CheckovAnnotation {
			lines = append(lines, annotation.Text)
			continue
		}
		hasTFLint = hasTFLint || annotation.Kind == hcl.TFLintAnnotation
		shared = append(shared, annotation.Text)
	}
	if hasTFLint && len(shared) > 1 {
		shared = []string{joinAnnotations(shared)}
	}

	var tokens hclwrite.Tokens
	for _, line := range append(lines, shared...) {
		tokens = append(tokens, newToken(hclsyntax.TokenComment, line+"\n"))
	}
	return tokens
}

// tflintRules matches the rules of a TFLint annotation, in the same way as
// TFLint does. It only reads the first annotation of a comment.
var tflintRules = regexp.MustCompile(`tflint-ignore: ([^\n*/#]+)`)

// joinAnnotations joins comments to a single one that has all of the rules of
// TFLint at the start, followed by everything else.
func joinAnnotations(comments []string) string {
	var rules, rest []string
	for _, comment := range comments {
		comment = strings.Join(strings.Fields(comment), " ")
		if match := tflintRules.FindStringSubmatchIndex(comment); match != nil {
			rules = append(rules, strings.TrimSpace(comment[match[2]:match[3]]))
			rest = append(rest, comment[:match[0]], comment[match[1]:])
		} else {
			rest = append(rest, comment)
		}
	}

	res := "# tflint-ignore: " + strings.Join(rules, ", ")
	for _, text := range rest {
		if text = strings.Trim(text, "#/* "); text != "" {
			res += " # " + text
		}
	}
	return res
}

// ofElement returns the annotations that go above of an element that starts at
// the given line, and the tokens of its value, which was evaluated from orig.
func (a *annotations) ofElement(line, parentLine int, orig, evaluated hhcl.Expression, eval hcl.Evaluator) ([]hcl.LinterAnnotation, hclwrite.Tokens) {
	outer := a.value
	defer func() { a.value = outer }()

	a.value = valueState{}
	for below := line + 1; below <= orig.Range().End.Line; below++ {
		for _, annotation := range a.byLine[below] {
			if annotation.Kind == hcl.TFLintAnnotation {
				a.value.below = append(a.value.below, annotation)
			}
		}
	}
	tokens := a.tokensForExpr(orig, evaluated, line, eval)
	return append(a.above(line, parentLine), a.joined(orig, evaluated, eval)...), tokens
}

// joined returns the annotations for the lines of a value that are generated in
// the first line of its element. This happens to lines in parentheses, because
// the generated code only has line breaks between the items of lists and objects.
//
// Trivy ignores the annotations of such lines in the source, so only the ones of
// TFLint are returned. It compares their line with the one where an expression
// starts, which is why an annotation for a closing bracket has no effect either.
//
// Code that was replaced by its value is not part of the generated line, so its
// annotations are not returned.
func (a *annotations) joined(orig, evaluated hhcl.Expression, eval hcl.Evaluator) []hcl.LinterAnnotation {
	if len(a.value.below) == 0 {
		return nil
	}
	starts := generatedLines(orig, evaluated, eval)

	var res []hcl.LinterAnnotation
	for _, annotation := range a.value.below {
		isJoined := a.value.splitLine == 0 || annotation.Line <= a.value.splitLine
		if isJoined && starts[annotation.Line] {
			res = append(res, annotation)
		}
	}
	return res
}

// generatedLines returns the lines of the source where the expressions start
// that are part of an evaluated expression.
func generatedLines(orig, evaluated hhcl.Expression, eval hcl.Evaluator) map[int]bool {
	lines := map[int]bool{}
	if _, isLiteral := evaluated.(*hclsyntax.LiteralValueExpr); isLiteral {
		// The value also replaces the parentheses and conditionals around it.
		for orig != nil {
			lines[orig.Range().Start.Line] = true
			switch expr := orig.(type) {
			case *hclsyntax.ParenthesesExpr:
				orig = expr.Expression
			case *hclsyntax.ConditionalExpr:
				orig, _ = branches(expr, eval)
			default:
				orig = nil
			}
		}
		return lines
	}

	// Evaluated expressions keep their range in the source, and a value has the
	// range of the expression it replaces.
	if node, ok := evaluated.(hclsyntax.Node); ok {
		_ = hclsyntax.VisitAll(node, func(node hclsyntax.Node) hhcl.Diagnostics {
			lines[node.Range().Start.Line] = true
			return nil
		})
	}
	return lines
}

// branches returns the branch that a conditional evaluates to and the other one,
// or nil if its condition is not known.
func branches(expr *hclsyntax.ConditionalExpr, eval hcl.Evaluator) (selected, other hhcl.Expression) {
	cond, err := eval.Eval(expr.Condition)
	if err != nil || cond.Type() != cty.Bool {
		return nil, nil
	}
	if cond.False() {
		return expr.FalseResult, expr.TrueResult
	}
	return expr.TrueResult, expr.FalseResult
}

// splitAt records the line of the source where the value of the current element
// is split into multiple lines.
func (a *annotations) splitAt(line int) {
	if a.value.splitLine == 0 {
		a.value.splitLine = line
	}
}

// tokensForExpr returns the tokens of an expression that was evaluated from
// orig, with the annotations inside of orig placed.
//
// The parentLine is the line where the element that contains the expression
// starts, see [annotations.above].
//
// Evaluation replaces an expression by its value if everything in it is known,
// in which case objects are sorted by key. That is why both expressions are
// visited side by side, matching object items by key and list items by index.
// Annotations in an expression that has no counterpart, like the arguments of a
// tm_ function, can't be placed.
func (a *annotations) tokensForExpr(orig, evaluated hhcl.Expression, parentLine int, eval hcl.Evaluator) hclwrite.Tokens {
	tokens := a.placeInExpr(orig, evaluated, parentLine, eval)
	if len(a.value.below) > 0 && a.value.splitLine == 0 && len(formattedLines(tokens)) > 1 {
		a.splitAt(orig.Range().Start.Line)
	}
	return tokens
}

func (a *annotations) placeInExpr(orig, evaluated hhcl.Expression, parentLine int, eval hcl.Evaluator) hclwrite.Tokens {
	rng := orig.Range()
	hasAnnotation := false
	for line := rng.Start.Line; line <= rng.End.Line && !hasAnnotation; line++ {
		hasAnnotation = len(a.above(line, parentLine)) > 0
	}
	if !hasAnnotation {
		return tokensWithoutEOF(evaluated)
	}

	if rng.Start.Line == parentLine && rng.End.Line == parentLine {
		return a.tokensForLine(evaluated, parentLine)
	}

	literal, isLiteral := evaluated.(*hclsyntax.LiteralValueExpr)

	switch orig := orig.(type) {
	case *hclsyntax.ParenthesesExpr:
		if isLiteral {
			return a.tokensForExpr(orig.Expression, literal, parentLine, eval)
		}
		if evaluated, ok := evaluated.(*hclsyntax.ParenthesesExpr); ok {
			res := hclwrite.Tokens{newToken(hclsyntax.TokenOParen, "(")}
			res = append(res, a.tokensForExpr(orig.Expression, evaluated.Expression, parentLine, eval)...)
			return append(res, newToken(hclsyntax.TokenCParen, ")"))
		}

	case *hclsyntax.ConditionalExpr:
		if isLiteral {
			selected, other := branches(orig, eval)
			if selected == nil {
				break
			}
			a.skip(other.Range())
			return a.tokensForExpr(selected, literal, parentLine, eval)
		}
		if evaluated, ok := evaluated.(*hclsyntax.ConditionalExpr); ok {
			res := a.tokensForExpr(orig.Condition, evaluated.Condition, parentLine, eval)
			res = append(res, newToken(hclsyntax.TokenQuestion, "?"))
			res = append(res, a.tokensForExpr(orig.TrueResult, evaluated.TrueResult, parentLine, eval)...)
			res = append(res, newToken(hclsyntax.TokenColon, ":"))
			return append(res, a.tokensForExpr(orig.FalseResult, evaluated.FalseResult, parentLine, eval)...)
		}

	case *hclsyntax.FunctionCallExpr:
		if evaluated, ok := evaluated.(*hclsyntax.FunctionCallExpr); ok && len(evaluated.Args) == len(orig.Args) {
			return a.tokensForFuncall(orig, evaluated, parentLine, eval)
		}

	case *hclsyntax.TupleConsExpr:
		if items, ok := tupleItems(evaluated); ok && len(items) == len(orig.Exprs) {
			return a.tokensForTuple(orig, items, parentLine, eval)
		}

	case *hclsyntax.ObjectConsExpr:
		if items, ok := objectItems(orig, evaluated, eval); ok {
			return a.tokensForObject(orig, items, parentLine, eval)
		}
	}
	if rng.Start.Line == rng.End.Line {
		return a.tokensForLine(evaluated, rng.Start.Line)
	}
	return tokensWithoutEOF(evaluated)
}

// tokensForLine returns the tokens of an evaluated expression whose source is a
// single line.
//
// The generated code has a line for each item of a list or object, so the
// annotations of TFLint are repeated for all of them. The ones of Trivy also
// apply to everything inside of the annotated element.
func (a *annotations) tokensForLine(evaluated hhcl.Expression, line int) hclwrite.Tokens {
	annotations := a.above(line, line)
	if len(annotations) == 0 {
		return tokensWithoutEOF(evaluated)
	}

	var override func(expr hhcl.Expression) hclwrite.Tokens
	tokensFor := func(expr hhcl.Expression) hclwrite.Tokens {
		tokens := ast.TokensForExpressionFunc(expr, override)
		return tokens[:len(tokens)-1]
	}
	override = func(expr hhcl.Expression) hclwrite.Tokens {
		var items []element
		if fn, ok := expr.(*hclsyntax.FunctionCallExpr); ok {
			isSplit := false
			for _, arg := range fn.Args {
				item := element{value: tokensFor(arg)}
				if isSplit {
					item.above = a.place(annotations)
				}
				items = append(items, item)
				isSplit = isSplit || len(formattedLines(item.value)) > 1
			}
			return funcallTokens(fn, items)
		}
		if exprs, ok := tupleItems(expr); ok && len(exprs) > 0 {
			for _, item := range exprs {
				items = append(items, element{above: a.place(annotations), value: tokensFor(item)})
			}
			return tupleTokens(items)
		}
		if objItems, ok := evaluatedItems(expr); ok && len(objItems) > 0 {
			for _, item := range objItems {
				items = append(items, element{above: a.place(annotations), key: item.key, value: tokensFor(item.value)})
			}
			return objectTokens(items)
		}
		return nil
	}

	tokens := tokensFor(evaluated)
	if !isCovered(tokens) {
		for _, annotation := range annotations {
			a.partial[annotation.Range.Start.Byte] = true
		}
	}
	return tokens
}

// isCovered tells if all lines of an expression are below of an annotation,
// except for the ones that only have brackets and operators. This is not possible
// for an operand that follows a list or object, because the language has no place
// for a comment there.
func isCovered(tokens hclwrite.Tokens) bool {
	for _, token := range tokens {
		if token.Type == hclsyntax.TokenOHeredoc {
			return true // the lines of a string are not code
		}
	}
	lines := formattedLines(tokens)
	for i := 1; i < len(lines); i++ {
		if !strings.HasPrefix(lines[i], "#") && !strings.HasPrefix(lines[i], "/") &&
			!strings.HasPrefix(lines[i-1], "#") && !strings.HasPrefix(lines[i-1], "/") &&
			hasOperand.MatchString(lines[i]) {
			return false
		}
	}
	return true
}

var hasOperand = regexp.MustCompile(`[\pL_"]`)

// formattedLines returns the lines that are generated for an expression.
func formattedLines(tokens hclwrite.Tokens) []string {
	code, err := fmt.FormatMultiline("a = "+string(tokens.Bytes())+"\n", "")
	if err != nil {
		return nil // reported when the whole file is formatted
	}
	lines := strings.Split(strings.TrimSpace(code), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return lines
}

func (a *annotations) tokensForFuncall(orig, evaluated *hclsyntax.FunctionCallExpr, parentLine int, eval hcl.Evaluator) hclwrite.Tokens {
	var args []element
	isSplit := false
	for i, arg := range evaluated.Args {
		line := orig.Args[i].Range().Start.Line
		above, value := a.ofElement(line, parentLine, orig.Args[i], arg, eval)
		item := element{value: value}
		if line != parentLine || isSplit || len(above) > len(a.above(line, parentLine)) {
			item.above = a.place(above)
		}
		if len(item.above) > 0 {
			a.splitAt(orig.Range().Start.Line)
		}
		args = append(args, item)
		isSplit = isSplit || len(formattedLines(item.value)) > 1
	}
	return funcallTokens(evaluated, args)
}

func (a *annotations) tokensForTuple(orig *hclsyntax.TupleConsExpr, exprs []hhcl.Expression, parentLine int, eval hcl.Evaluator) hclwrite.Tokens {
	a.splitAt(orig.Range().Start.Line)
	var items []element
	for i, expr := range exprs {
		above, value := a.ofElement(orig.Exprs[i].Range().Start.Line, parentLine, orig.Exprs[i], expr, eval)
		items = append(items, element{above: a.place(above), value: value})
	}
	return tupleTokens(items)
}

func (a *annotations) tokensForObject(orig *hclsyntax.ObjectConsExpr, objItems []objectItem, parentLine int, eval hcl.Evaluator) hclwrite.Tokens {
	a.splitAt(orig.Range().Start.Line)
	var items []element
	for _, item := range objItems {
		above, value := a.tokensForItem(orig.Items[item.origin], item.value, parentLine, eval)
		items = append(items, element{above: above, key: item.key, value: value})
	}
	return objectTokens(items)
}

// element is a generated item of a list or object, or an argument of a function.
type element struct {
	above hclwrite.Tokens
	key   hclwrite.Tokens // only for objects
	value hclwrite.Tokens
}

// funcallTokens returns the tokens of a function call. Its arguments stay on the
// same line, unless there is an annotation above.
func funcallTokens(fn *hclsyntax.FunctionCallExpr, args []element) hclwrite.Tokens {
	res := hclwrite.Tokens{newToken(hclsyntax.TokenIdent, fn.Name), newToken(hclsyntax.TokenOParen, "(")}
	for i, arg := range args {
		if i > 0 {
			res = append(res, newToken(hclsyntax.TokenComma, ","))
		}
		if len(arg.above) > 0 {
			res = append(res, newToken(hclsyntax.TokenNewline, "\n"))
			res = append(res, arg.above...)
		}
		res = append(res, arg.value...)
	}
	if fn.ExpandFinal {
		res = append(res, newToken(hclsyntax.TokenEllipsis, "..."))
	}
	return append(res, newToken(hclsyntax.TokenCParen, ")"))
}

func tupleTokens(items []element) hclwrite.Tokens {
	res := hclwrite.Tokens{newToken(hclsyntax.TokenOBrack, "["), newToken(hclsyntax.TokenNewline, "\n")}
	for _, item := range items {
		res = append(res, item.above...)
		res = append(res, item.value...)
		res = append(res, newToken(hclsyntax.TokenComma, ","), newToken(hclsyntax.TokenNewline, "\n"))
	}
	return append(res, newToken(hclsyntax.TokenCBrack, "]"))
}

func objectTokens(items []element) hclwrite.Tokens {
	res := hclwrite.Tokens{newToken(hclsyntax.TokenOBrace, "{"), newToken(hclsyntax.TokenNewline, "\n")}
	for _, item := range items {
		res = append(res, item.above...)
		res = append(res, item.key...)
		res = append(res, newToken(hclsyntax.TokenEqual, "="))
		res = append(res, item.value...)
		res = append(res, newToken(hclsyntax.TokenNewline, "\n"))
	}
	return append(res, newToken(hclsyntax.TokenCBrace, "}"))
}

// tokensForItem returns the annotations that go above of an object item, and the
// tokens of its evaluated value.
func (a *annotations) tokensForItem(orig hclsyntax.ObjectConsItem, evaluated hhcl.Expression, parentLine int, eval hcl.Evaluator) (above, value hclwrite.Tokens) {
	annotations, value := a.ofElement(orig.KeyExpr.Range().Start.Line, parentLine, orig.ValueExpr, evaluated, eval)
	return a.place(annotations), value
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
		// Conditionals convert tuples to lists if their branches differ.
		if typ := evaluated.Val.Type(); evaluated.Val.IsNull() || !typ.IsTupleType() && !typ.IsListType() {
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
	name   string // only known if all of the object is known
	key    hclwrite.Tokens
	value  hhcl.Expression
	origin int // index of the item in the original object
}

// objectItems returns the items of an object that was evaluated from orig, in
// the order they are generated.
func objectItems(orig *hclsyntax.ObjectConsExpr, evaluated hhcl.Expression, eval hcl.Evaluator) ([]objectItem, bool) {
	items, ok := evaluatedItems(evaluated)
	if _, isLiteral := evaluated.(*hclsyntax.LiteralValueExpr); !ok || !isLiteral {
		return items, ok
	}
	origins := objectKeys(orig, eval)
	for i := range items {
		if items[i].origin, ok = origins[items[i].name]; !ok {
			return nil, false
		}
	}
	return items, true
}

// evaluatedItems returns the items of an evaluated object, with their own index
// as the origin.
func evaluatedItems(evaluated hhcl.Expression) ([]objectItem, bool) {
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
		// Conditionals convert objects to maps if their branches differ.
		if typ := evaluated.Val.Type(); evaluated.Val.IsNull() || !typ.IsObjectType() && !typ.IsMapType() {
			return nil, false
		}
		for it := evaluated.Val.ElementIterator(); it.Next(); {
			key, val := it.Element()
			keyTokens := ast.TokensForValue(key)
			if hclsyntax.ValidIdentifier(key.AsString()) {
				keyTokens = hclwrite.Tokens{newToken(hclsyntax.TokenIdent, key.AsString())}
			}
			items = append(items, objectItem{
				name:   key.AsString(),
				key:    keyTokens,
				value:  &hclsyntax.LiteralValueExpr{Val: val},
				origin: len(items),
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
