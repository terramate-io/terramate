// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"path/filepath"

	"github.com/hashicorp/go-version"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// readConfig is a configuration that is read with read_terragrunt_config.
type readConfig struct {
	evaluating bool

	val     cty.Value
	reasons []string
	err     error
}

// readConfig evaluates the configuration at path as a whole, once, and
// records the files that it reads.
func (r *run) readConfig(path string) *readConfig {
	if read, ok := r.readConfigs[path]; ok {
		if read.evaluating {
			return &readConfig{
				val:     cty.DynamicVal,
				reasons: []string{path + " reads itself"},
			}
		}
		return read
	}
	read := &readConfig{evaluating: true}
	r.readConfigs[path] = read
	defer func() { read.evaluating = false }()

	switch filepath.Base(path) {
	case stackFileName, valuesFileName:
		read.val = cty.DynamicVal
		read.reasons = []string{"the values of Terragrunt Stacks are not known to Terramate"}
		return read
	}

	f, err := r.x.parse(path)
	if err != nil {
		read.err = err
		return read
	}
	s := r.newScope(f, path)
	if err := s.loadIncludes(); err != nil {
		read.err = err
		return read
	}
	read.val, read.reasons = s.configValue()

	s.sweep()
	for _, inc := range s.includes {
		r.read(inc.path)
		inc.scope.sweep()
	}
	return read
}

// configValue returns the configuration of the file as a value. The parts
// that cannot be evaluated are not known.
func (s *scope) configValue() (cty.Value, []string) {
	if s.configVal != nil {
		return *s.configVal, s.configReasons
	}
	if s.evaluatingConfig {
		return cty.DynamicVal, []string{s.file.path + " refers to itself"}
	}
	s.evaluatingConfig = true
	defer func() { s.evaluatingConfig = false }()

	vals, reasons := s.bodyValues(s.file.body, true)

	locals := map[string]cty.Value{}
	for name := range s.file.locals {
		l := s.local(name)
		locals[name] = l.val
		reasons = append(reasons, l.reasons...)
	}
	if len(locals) > 0 {
		vals["locals"] = cty.ObjectVal(locals)
	}

	val := cty.ObjectVal(vals)
	s.configVal, s.configReasons = &val, unique(reasons)
	return val, s.configReasons
}

// bodyValues returns the values of the attributes and blocks of body. Blocks
// without labels are objects, blocks with labels are objects by their first
// label.
func (s *scope) bodyValues(body *hclsyntax.Body, top bool) (map[string]cty.Value, []string) {
	vals := map[string]cty.Value{}
	var reasons []string
	for _, attr := range sortedAttrs(body) {
		val, valReasons, _ := s.eval(attr.Expr)
		vals[attr.Name] = val
		reasons = append(reasons, valReasons...)
	}

	blocks := map[string]map[string]cty.Value{}
	for _, block := range body.Blocks {
		if top && (block.Type == "locals" || block.Type == "include") {
			continue
		}
		blockVals, blockReasons := s.bodyValues(block.Body, false)
		reasons = append(reasons, blockReasons...)

		byType, ok := blocks[block.Type]
		if !ok {
			byType = map[string]cty.Value{}
			blocks[block.Type] = byType
		}
		if len(block.Labels) > 0 {
			byType[block.Labels[0]] = cty.ObjectVal(blockVals)
			continue
		}
		for name, val := range blockVals {
			byType[name] = val
		}
	}
	for blockType, byType := range blocks {
		vals[blockType] = cty.ObjectVal(byType)
	}
	return vals, reasons
}

// featureValue returns the value of the variable feature. A feature flag has
// its default value.
func (s *scope) featureValue() cty.Value {
	if s.featureVal != nil {
		return *s.featureVal
	}
	features := map[string]cty.Value{}
	for _, block := range s.file.features {
		if len(block.Labels) == 0 {
			continue
		}
		val := cty.DynamicVal
		if def := attr(block, "default"); def != nil {
			val, _, _ = s.eval(def.Expr)
		}
		features[block.Labels[0]] = cty.ObjectVal(map[string]cty.Value{"value": val})
	}
	val := cty.ObjectVal(features)
	s.featureVal = &val
	return val
}

// constraintCheckFunc returns the function constraint_check, which tells if
// a version satisfies a constraint.
func constraintCheckFunc() function.Function {
	return function.New(&function.Spec{
		VarParam: knownParam,
		Type:     function.StaticReturnType(cty.Bool),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			params, err := stringParams(args)
			if err != nil {
				return cty.UnknownVal(cty.Bool), err
			}
			if len(params) != 2 {
				return cty.UnknownVal(cty.Bool),
					errors.E("constraint_check expects 2 arguments but got %d", len(params))
			}
			v, err := version.NewSemver(params[0])
			if err != nil {
				return cty.UnknownVal(cty.Bool), errors.E(err, "invalid version %q", params[0])
			}
			constraint, err := version.NewConstraint(params[1])
			if err != nil {
				return cty.UnknownVal(cty.Bool), errors.E(err, "invalid version constraint %q", params[1])
			}
			return cty.BoolVal(constraint.Check(v)), nil
		},
	})
}
