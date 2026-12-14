// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"sort"
	"strings"

	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/terramate/errors"
)

// evaluatedBlocks are the blocks that every verified Terragrunt version
// evaluates to load a configuration, whatever uses their values. The inputs
// and the other blocks and attributes are only evaluated to run the unit, so
// the configuration loads if they fail.
var evaluatedBlocks = map[string]struct{}{
	"terraform":    {},
	"dependency":   {},
	"dependencies": {},
	"exclude":      {},
	"errors":       {},
}

// evaluatedToLoad tells if Terragrunt evaluates the block or attribute of a
// configuration to load it: one of the evaluatedBlocks, or one that has a
// check of its own. In the JSON syntax, some of the blocks are attributes.
func evaluatedToLoad(name string) bool {
	switch name {
	case "locals", "feature", "include", attrIAMRole, attrIAMWebIdentityToken:
		return true
	}
	_, ok := evaluatedBlocks[name]
	return ok
}

// checkValues fails if a value fails that Terragrunt evaluates to load the
// configuration, also if no fact needs it: the default of a feature flag, a
// local, the IAM role and its token, or a value of the evaluatedBlocks, of
// the file or of a file that it includes and merges.
//
// Terragrunt before 1.2.4 also fails on an include that is not merged, and
// 1.2.4 does not evaluate it, so it is not checked. A value that Terramate
// does not know does not fail. The check runs in the sweep, so a command or
// a call to AWS that no fact needs is not made, and its value is not known.
func (s *scope) checkValues() error {
	if err := s.checkOwnValues(); err != nil {
		return err
	}
	for _, inc := range s.includes {
		if inc.strategy == strategyNoMerge {
			continue
		}
		if err := inc.scope.checkOwnValues(); err != nil {
			return err
		}
	}
	return nil
}

// checkOwnValues does what checkValues does for the file of the scope.
func (s *scope) checkOwnValues() error {
	if err := s.checkRole(); err != nil {
		return err
	}
	if _, _, reasons, failed := s.featureDefaults(); failed {
		return errors.E(s.file.features[0].DefRange(), "evaluating the defaults of the feature flags: %s",
			strings.Join(unique(reasons), "; "))
	}
	locals := make([]*hclsyntax.Attribute, 0, len(s.file.locals))
	for _, attr := range s.file.locals {
		locals = append(locals, attr)
	}
	sort.Slice(locals, func(i, j int) bool {
		return locals[i].NameRange.Start.Byte < locals[j].NameRange.Start.Byte
	})
	for _, attr := range locals {
		if l := s.local(attr.Name); l.failed {
			return failedValue(attr, "local."+attr.Name, l.reasons)
		}
	}
	// In the JSON syntax, the blocks that no fact comes from are attributes.
	for _, attr := range sortedAttrs(s.file.body) {
		if _, ok := evaluatedBlocks[attr.Name]; !ok {
			continue
		}
		if _, reasons, _, failed := s.evalFailing(attr.Expr); failed {
			return failedValue(attr, attr.Name, reasons)
		}
	}
	for _, block := range s.file.body.Blocks {
		if _, ok := evaluatedBlocks[block.Type]; !ok {
			continue
		}
		if err := s.checkBlock(block, block.Type); err != nil {
			return err
		}
	}
	return nil
}

// checkBlock fails if a value of the block, or of a block in it, fails.
func (s *scope) checkBlock(block *hclsyntax.Block, what string) error {
	for _, attr := range sortedAttrs(block.Body) {
		if _, reasons, _, failed := s.evalFailing(attr.Expr); failed {
			return failedValue(attr, what+"."+attr.Name, reasons)
		}
	}
	for _, nested := range block.Body.Blocks {
		if err := s.checkBlock(nested, what+"."+nested.Type); err != nil {
			return err
		}
	}
	return nil
}

// failedValue returns the error of an attribute whose value fails.
func failedValue(attr *hclsyntax.Attribute, what string, reasons []string) error {
	return errors.E(attr.Expr.Range(), "evaluating %s: %s", what, strings.Join(reasons, "; "))
}
