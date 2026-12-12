// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package hcl

import (
	"regexp"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
)

// linterAnnotation matches the comments that TFLint, Trivy (which includes
// tfsec) and Checkov read to ignore an issue. Like these tools do, it accepts
// an annotation at any position of the comment.
//
// The tflint-ignore-file annotation is left out, since it is only valid in the
// first line of a file.
var linterAnnotation = regexp.MustCompile(
	`tflint-ignore: ` +
		`|\b(?:trivy|tfsec):(?:\S*:)?ignore:` +
		`|\b(?:checkov|bridgecrew|cortex):skip=`,
)

// LinterAnnotations returns the comments of src that contain a linter
// annotation and that are within the given range, in source order. It returns
// nil if src is not available.
func LinterAnnotations(src []byte, filename string, within hcl.Range) hclsyntax.Tokens {
	if len(src) < within.End.Byte || !linterAnnotation.Match(src[within.Start.Byte:within.End.Byte]) {
		return nil
	}

	// The syntax tree has no comments, only the lexer provides them. The errors
	// are ignored because src is already parsed.
	tokens, _ := hclsyntax.LexConfig(src, filename, hcl.InitialPos)

	var annotations hclsyntax.Tokens
	for _, token := range tokens {
		if token.Type == hclsyntax.TokenComment &&
			token.Range.Start.Byte >= within.Start.Byte &&
			token.Range.End.Byte <= within.End.Byte &&
			linterAnnotation.Match(token.Bytes) {
			annotations = append(annotations, token)
		}
	}
	return annotations
}
