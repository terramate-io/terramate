// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
)

// bareInclude marks the include block in the block types of the JSON
// syntax. It has a label or none.
const bareInclude = -1

// jsonBlocks are the blocks of a configuration that the facts come from,
// with the number of their labels. Everything else is read as an attribute,
// which is how Terramate sees the blocks that it does not need.
var jsonBlocks = map[string]int{
	"locals":       0,
	"include":      bareInclude,
	"terraform":    0,
	"dependency":   1,
	"dependencies": 0,
	"feature":      1,
}

// jsonTerraformBlocks are the blocks of the terraform block.
var jsonTerraformBlocks = map[string]int{
	"extra_arguments": 1,
}

// jsonNode is a value of a JSON document. The properties of an object keep
// the order of the document.
type jsonNode struct {
	// val is nil, a bool, a json.Number, a string, a []*jsonNode or a
	// []jsonProperty.
	val    any
	offset int
}

type jsonProperty struct {
	name string
	node *jsonNode
}

// jsonParser converts a configuration in the JSON syntax into the syntax
// tree of the native syntax.
type jsonParser struct {
	src  []byte
	path string
	dec  *json.Decoder

	// notTemplates has the errors of the strings that are not templates, by
	// the expression that stands for each string.
	notTemplates map[hclsyntax.Expression]hcl.Diagnostics
}

// parseJSON parses a configuration in the JSON syntax. It also returns the
// errors of the strings that are not templates, by the expression that stands
// for each string. Such a string is an error when it is evaluated.
func parseJSON(src []byte, path string) (*hclsyntax.Body, map[hclsyntax.Expression]hcl.Diagnostics, error) {
	p := &jsonParser{
		src:          src,
		path:         path,
		dec:          json.NewDecoder(bytes.NewReader(src)),
		notTemplates: map[hclsyntax.Expression]hcl.Diagnostics{},
	}
	p.dec.UseNumber()

	root, err := p.decode()
	if err != nil {
		return nil, nil, errors.E(err, p.rangeAt(int(p.dec.InputOffset())), "parsing the JSON syntax")
	}
	if _, err := p.dec.Token(); err != io.EOF {
		return nil, nil, errors.E(p.rangeAt(int(p.dec.InputOffset())), "unexpected content after the JSON document")
	}
	// An array of objects is one configuration.
	objects := []*jsonNode{root}
	if elems, ok := root.val.([]*jsonNode); ok {
		objects = elems
	}
	var properties []jsonProperty
	for _, object := range objects {
		objectProperties, ok := object.val.([]jsonProperty)
		if !ok {
			return nil, nil, errors.E(p.rangeAt(object.offset),
				"a configuration in the JSON syntax must be an object or an array of objects")
		}
		properties = append(properties, objectProperties...)
	}
	body, err := p.body(root.offset, properties, jsonBlocks)
	if err != nil {
		return nil, nil, err
	}
	return body, p.notTemplates, nil
}

// decode reads the next value of the document.
func (p *jsonParser) decode() (*jsonNode, error) {
	node := &jsonNode{offset: p.nextOffset()}
	tok, err := p.dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		node.val = tok
		return node, nil
	}

	if delim == '[' {
		elems := []*jsonNode{}
		for p.dec.More() {
			elem, err := p.decode()
			if err != nil {
				return nil, err
			}
			elems = append(elems, elem)
		}
		node.val = elems
	} else {
		properties := []jsonProperty{}
		for p.dec.More() {
			name, err := p.dec.Token()
			if err != nil {
				return nil, err
			}
			val, err := p.decode()
			if err != nil {
				return nil, err
			}
			properties = append(properties, jsonProperty{name: name.(string), node: val})
		}
		node.val = properties
	}
	// The closing delimiter.
	if _, err := p.dec.Token(); err != nil {
		return nil, err
	}
	return node, nil
}

// nextOffset returns the offset of the next value of the document.
func (p *jsonParser) nextOffset() int {
	offset := int(p.dec.InputOffset())
	for offset < len(p.src) && bytes.IndexByte([]byte(" \t\r\n:,"), p.src[offset]) >= 0 {
		offset++
	}
	return offset
}

// rangeAt returns the position of the offset in the document.
func (p *jsonParser) rangeAt(offset int) hcl.Range {
	offset = min(offset, len(p.src))
	before := p.src[:offset]
	pos := hcl.Pos{
		Line:   1 + bytes.Count(before, []byte("\n")),
		Column: 1 + offset - (bytes.LastIndexByte(before, '\n') + 1),
		Byte:   offset,
	}
	return hcl.Range{Filename: p.path, Start: pos, End: pos}
}

// body converts the properties of an object into a body. The properties
// with the names of blocks are blocks, the others are attributes.
func (p *jsonParser) body(offset int, properties []jsonProperty, blocks map[string]int) (*hclsyntax.Body, error) {
	rng := p.rangeAt(offset)
	body := &hclsyntax.Body{
		Attributes: hclsyntax.Attributes{},
		SrcRange:   rng,
		EndRange:   rng,
	}
	for _, property := range properties {
		labels, isBlock := blocks[property.name]
		if !isBlock {
			expr, err := p.expr(property.node)
			if err != nil {
				return nil, err
			}
			attrRange := p.rangeAt(property.node.offset)
			if _, exists := body.Attributes[property.name]; exists {
				return nil, errors.E(attrRange, "the attribute %s is set more than once", property.name)
			}
			body.Attributes[property.name] = &hclsyntax.Attribute{
				Name:        property.name,
				Expr:        expr,
				SrcRange:    attrRange,
				NameRange:   attrRange,
				EqualsRange: attrRange,
			}
			continue
		}
		found, err := p.blocks(property.name, nil, labels, property.node)
		if err != nil {
			return nil, err
		}
		body.Blocks = append(body.Blocks, found...)
	}
	return body, nil
}

// blocks converts the value of a property with the name of a block into the
// blocks of that type. A block is an object. Its labels are the names of
// the properties of nested objects, and an array holds several blocks.
func (p *jsonParser) blocks(blockType string, labels []string, missingLabels int, node *jsonNode) ([]*hclsyntax.Block, error) {
	if node.val == nil {
		// A block that is null is not there.
		return nil, nil
	}
	if elems, ok := node.val.([]*jsonNode); ok {
		var blocks []*hclsyntax.Block
		for _, elem := range elems {
			found, err := p.blocks(blockType, labels, missingLabels, elem)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, found...)
		}
		return blocks, nil
	}

	properties, ok := node.val.([]jsonProperty)
	if !ok {
		return nil, errors.E(p.rangeAt(node.offset), "the block %s must be an object", blockType)
	}

	if missingLabels == bareInclude {
		// As in Terragrunt, an include that has a path is a block without
		// label.
		missingLabels = 1
		for _, property := range properties {
			if _, isString := property.node.val.(string); isString && property.name == "path" {
				missingLabels = 0
			}
		}
	}
	if missingLabels > 0 {
		var blocks []*hclsyntax.Block
		for _, property := range properties {
			withLabel := append(labels[:len(labels):len(labels)], property.name)
			found, err := p.blocks(blockType, withLabel, missingLabels-1, property.node)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, found...)
		}
		return blocks, nil
	}

	var nested map[string]int
	if blockType == "terraform" {
		nested = jsonTerraformBlocks
	}
	body, err := p.body(node.offset, properties, nested)
	if err != nil {
		return nil, err
	}
	rng := p.rangeAt(node.offset)
	labelRanges := make([]hcl.Range, len(labels))
	for i := range labelRanges {
		labelRanges[i] = rng
	}
	return []*hclsyntax.Block{{
		Type:            blockType,
		Labels:          labels,
		Body:            body,
		TypeRange:       rng,
		LabelRanges:     labelRanges,
		OpenBraceRange:  rng,
		CloseBraceRange: rng,
	}}, nil
}

// expr converts a value into an expression. A string is a template.
func (p *jsonParser) expr(node *jsonNode) (hclsyntax.Expression, error) {
	rng := p.rangeAt(node.offset)
	switch val := node.val.(type) {
	case nil:
		return &hclsyntax.LiteralValueExpr{Val: cty.NullVal(cty.DynamicPseudoType), SrcRange: rng}, nil
	case bool:
		return &hclsyntax.LiteralValueExpr{Val: cty.BoolVal(val), SrcRange: rng}, nil
	case json.Number:
		num, err := cty.ParseNumberVal(val.String())
		if err != nil {
			return nil, errors.E(err, rng, "parsing the number %s", val)
		}
		return &hclsyntax.LiteralValueExpr{Val: num, SrcRange: rng}, nil
	case string:
		expr, diags := hclsyntax.ParseTemplate([]byte(val), p.path, rng.Start)
		if diags.HasErrors() {
			// The string is not a template. Terragrunt fails when it
			// evaluates it, and so does Terramate, which may not need it.
			literal := &hclsyntax.LiteralValueExpr{Val: cty.StringVal(val), SrcRange: rng}
			p.notTemplates[literal] = diags
			return literal, nil
		}
		return expr, nil
	case []*jsonNode:
		tuple := &hclsyntax.TupleConsExpr{SrcRange: rng, OpenRange: rng}
		for _, elem := range val {
			expr, err := p.expr(elem)
			if err != nil {
				return nil, err
			}
			tuple.Exprs = append(tuple.Exprs, expr)
		}
		return tuple, nil
	case []jsonProperty:
		object := &hclsyntax.ObjectConsExpr{SrcRange: rng, OpenRange: rng}
		for _, property := range val {
			expr, err := p.expr(property.node)
			if err != nil {
				return nil, err
			}
			object.Items = append(object.Items, hclsyntax.ObjectConsItem{
				KeyExpr: &hclsyntax.LiteralValueExpr{
					Val:      cty.StringVal(property.name),
					SrcRange: p.rangeAt(property.node.offset),
				},
				ValueExpr: expr,
			})
		}
		return object, nil
	}
	return nil, errors.E(rng, "unexpected JSON value")
}
