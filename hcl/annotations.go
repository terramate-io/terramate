// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package hcl

import (
	"bytes"
	"cmp"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
)

// LinterAnnotation is a comment that a linter reads to ignore an issue.
type LinterAnnotation struct {
	Kind  LinterAnnotationKind
	Text  string
	Range hcl.Range

	// Line is the line the annotation applies to. This is its own line if there
	// is code on it, or else the line below. It is zero if there is no code on
	// the line below either, in which case linters ignore the annotation.
	//
	// It has no meaning for [CheckovAnnotation].
	Line int
}

// LinterAnnotationKind tells how an annotation is applied.
type LinterAnnotationKind int

const (
	// TFLintAnnotation ignores the issues of a single line.
	TFLintAnnotation LinterAnnotationKind = iota + 1
	// TrivyAnnotation ignores the issues of the element that starts at a line,
	// including everything inside of the element. Trivy also supports the
	// annotations of tfsec, its predecessor.
	TrivyAnnotation
	// CheckovAnnotation ignores the issues of the block that contains it.
	CheckovAnnotation
)

// linterAnnotations are the patterns of the supported annotations. Like the
// linters do, they accept an annotation at any position of the comment.
//
// The tflint-ignore-file annotation is left out, since it is only valid in the
// first line of a file.
var linterAnnotations = []struct {
	kind    LinterAnnotationKind
	pattern *regexp.Regexp
}{
	{TFLintAnnotation, regexp.MustCompile(`tflint-ignore: `)},
	{TrivyAnnotation, regexp.MustCompile(`\b(?:trivy|tfsec):(?:\S*:)?ignore:`)},
	{CheckovAnnotation, regexp.MustCompile(`\b(?:checkov|bridgecrew|cortex):skip=`)},
}

func linterAnnotationKind(text []byte) (LinterAnnotationKind, bool) {
	for _, annotation := range linterAnnotations {
		if annotation.pattern.Match(text) {
			return annotation.kind, true
		}
	}
	return 0, false
}

// LinterAnnotations returns a function that returns the linter annotations of src
// that are within the given range, in source order. They are read on the first
// call. There are none if src is not available.
func LinterAnnotations(src []byte, filename string, within hcl.Range) func() []LinterAnnotation {
	return sync.OnceValue(func() []LinterAnnotation {
		return readLinterAnnotations(src, filename, within)
	})
}

func readLinterAnnotations(src []byte, filename string, within hcl.Range) []LinterAnnotation {
	if len(src) < within.End.Byte {
		return nil
	}
	// Most code has no annotations. This is checked with the text that all of the
	// patterns have in common, because regular expressions are slow for it.
	code := src[within.Start.Byte:within.End.Byte]
	if !bytes.Contains(code, []byte("ignore:")) && !bytes.Contains(code, []byte(":skip=")) {
		return nil
	}

	// The syntax tree has no comments, only the lexer provides them. The errors
	// are ignored because src is already parsed.
	tokens, _ := hclsyntax.LexConfig(src, filename, hcl.InitialPos)

	var annotations []LinterAnnotation
	for i, token := range tokens {
		if token.Type != hclsyntax.TokenComment ||
			token.Range.Start.Byte < within.Start.Byte ||
			token.Range.End.Byte > within.End.Byte {
			continue
		}
		if _, ok := linterAnnotationKind(token.Bytes); ok {
			annotations = append(annotations, splitComment(token, annotatedLine(tokens, i))...)
		}
	}
	return annotations
}

// splitComment returns the annotations of a comment that applies to the given
// line. This is a single one for the whole comment, unless it has annotations of
// Checkov and of another linter. These are split, because they need to be at
// different places.
func splitComment(comment hclsyntax.Token, line int) []LinterAnnotation {
	type match struct {
		start     int
		isCheckov bool
	}
	var matches []match
	for _, annotation := range linterAnnotations {
		for _, loc := range annotation.pattern.FindAllIndex(comment.Bytes, -1) {
			matches = append(matches, match{loc[0], annotation.kind == CheckovAnnotation})
		}
	}
	slices.SortFunc(matches, func(a, b match) int { return cmp.Compare(a.start, b.start) })

	starts := []int{0}
	for i := 1; i < len(matches); i++ {
		if matches[i].isCheckov != matches[i-1].isCheckov {
			starts = append(starts, matches[i].start)
		}
	}

	var annotations []LinterAnnotation
	for i, start := range starts {
		text, rng := comment.Bytes[start:], comment.Range
		rng.Start = advance(rng.Start, comment.Bytes[:start])
		if i+1 < len(starts) {
			text = comment.Bytes[start:starts[i+1]]
			rng.End = advance(rng.Start, text)
		}
		kind, _ := linterAnnotationKind(text)
		annotation := LinterAnnotation{
			Kind:  kind,
			Text:  string(bytes.TrimSpace(text)),
			Range: rng,
			Line:  line,
		}
		if len(starts) > 1 {
			words := strings.Join(strings.Fields(annotation.Text), " ")
			annotation.Text = "# " + strings.Trim(words, "#/* ")
		}
		annotations = append(annotations, annotation)
	}
	return annotations
}

// advance returns the position after the given text.
func advance(pos hcl.Pos, text []byte) hcl.Pos {
	pos.Byte += len(text)
	if i := bytes.LastIndexByte(text, '\n'); i >= 0 {
		pos.Line += bytes.Count(text, []byte("\n"))
		pos.Column = 1
		text = text[i+1:]
	}
	pos.Column += utf8.RuneCount(text)
	return pos
}

// annotatedLine returns the line that the comment at tokens[pos] applies to, or
// zero if there is none.
func annotatedLine(tokens hclsyntax.Tokens, pos int) int {
	start := tokens[pos].Range.Start.Line

	for i := pos - 1; i >= 0 && lastLine(tokens[i]) == start; i-- {
		if isCode(tokens[i]) {
			return start
		}
	}

	line := lastLine(tokens[pos])
	for _, token := range tokens[pos+1:] {
		next := token.Range.Start.Line
		switch {
		case next > line+1:
			return 0 // there is a blank line in between
		case isCode(token):
			return next
		case token.Type == hclsyntax.TokenComment:
			line = lastLine(token)
		}
	}
	return 0
}

func isCode(token hclsyntax.Token) bool {
	switch token.Type {
	case hclsyntax.TokenComment, hclsyntax.TokenNewline, hclsyntax.TokenEOF:
		return false
	}
	return true
}

// lastLine returns the last line of a token. Tokens that include the newline,
// like most comments, end at the first column of the next line.
func lastLine(token hclsyntax.Token) int {
	if bytes.HasSuffix(token.Bytes, []byte("\n")) {
		return token.Range.End.Line - 1
	}
	return token.Range.End.Line
}
