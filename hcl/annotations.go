// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package hcl

import (
	"bytes"
	"regexp"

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

// LinterAnnotations returns the linter annotations of src that are within the
// given range, in source order. It returns nil if src is not available.
func LinterAnnotations(src []byte, filename string, within hcl.Range) []LinterAnnotation {
	if len(src) < within.End.Byte {
		return nil
	}
	if _, ok := linterAnnotationKind(src[within.Start.Byte:within.End.Byte]); !ok {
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
		if kind, ok := linterAnnotationKind(token.Bytes); ok {
			annotations = append(annotations, LinterAnnotation{
				Kind:  kind,
				Text:  string(bytes.TrimSpace(token.Bytes)),
				Range: token.Range,
				Line:  annotatedLine(tokens, i),
			})
		}
	}
	return annotations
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
