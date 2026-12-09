// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"path/filepath"
	"strings"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
)

// The merge strategies of an include block.
const (
	strategyNoMerge = "no_merge"
	strategyShallow = "shallow"
	strategyDeep    = "deep"
)

// varFileFlag is the flag that passes a var file in the arguments of an
// extra_arguments block.
const varFileFlag = "-var-file="

// include is an evaluated include block.
type include struct {
	// name is the label of the block. It is empty for a block without label.
	name string

	// path is the included file.
	path string

	expose   bool
	strategy string

	// scope evaluates the included file for the including configuration.
	scope *scope
}

// loadIncludes evaluates the include blocks of the file.
func (s *scope) loadIncludes() error {
	s.loadingIncludes = true
	defer func() { s.loadingIncludes = false }()

	for _, block := range s.file.includes {
		inc := &include{strategy: strategyShallow}
		if len(block.Labels) > 0 {
			inc.name = block.Labels[0]
		}

		pathAttr := attr(block, "path")
		if pathAttr == nil {
			return errors.E(block.DefRange(), "the include block has no path")
		}
		path, err := s.needString(pathAttr, "include.path")
		if err != nil {
			return err
		}
		inc.path = resolvePath(filepath.Dir(s.cfgPath), path)

		if exposeAttr := attr(block, "expose"); exposeAttr != nil {
			inc.expose, err = s.needBool(exposeAttr, "include.expose")
			if err != nil {
				return err
			}
		}
		if strategyAttr := attr(block, "merge_strategy"); strategyAttr != nil {
			inc.strategy, err = s.needString(strategyAttr, "include.merge_strategy")
			if err != nil {
				return err
			}
			switch inc.strategy {
			case strategyNoMerge, strategyShallow, strategyDeep:
			default:
				return errors.E(strategyAttr.Expr.Range(),
					"include.merge_strategy must be one of %s, %s or %s but is %q",
					strategyNoMerge, strategyShallow, strategyDeep, inc.strategy)
			}
		}

		included, err := s.run.x.parse(inc.path)
		if err != nil {
			return errors.E(err, pathAttr.Expr.Range(), "reading the included configuration %s", inc.path)
		}
		if len(included.includes) > 0 {
			return errors.E(included.includes[0].DefRange(),
				"%s is included by %s and includes a configuration itself, but Terragrunt allows only one level of includes",
				inc.path, s.file.path)
		}
		inc.scope = s.run.newScope(included, s.cfgPath)
		inc.scope.includedBy = inc
		s.includes = append(s.includes, inc)
	}
	return nil
}

// selectedInclude returns the include that the path functions of Terragrunt
// refer to. It is nil if there is none.
func (s *scope) selectedInclude(params []string) (*include, error) {
	if s.includedBy != nil {
		return s.includedBy, nil
	}
	if s.loadingIncludes {
		return nil, nil
	}
	byName := s.includesByName()
	switch len(byName) {
	case 0:
		return nil, nil
	case 1:
		for _, inc := range byName {
			return inc, nil
		}
	}
	if len(params) != 1 {
		return nil, errors.E("the configuration has several include blocks, so the name of one is expected")
	}
	inc, ok := byName[params[0]]
	if !ok {
		return nil, errors.E("there is no include block with the name %q", params[0])
	}
	return inc, nil
}

// includesByName returns the includes of the file by their name. If a name
// is used more than once, the last block wins.
func (s *scope) includesByName() map[string]*include {
	byName := map[string]*include{}
	for _, inc := range s.includes {
		byName[inc.name] = inc
	}
	return byName
}

// includeValue returns the value of the variable include, which gives access
// to the exposed includes.
func (s *scope) includeValue() (cty.Value, []string) {
	if s.includedBy != nil {
		return cty.DynamicVal, []string{"an included configuration has no includes"}
	}
	if s.loadingIncludes {
		return cty.DynamicVal, []string{"an include block cannot refer to an include"}
	}
	if s.includeVal != nil {
		return *s.includeVal, s.includeReasons
	}

	byName := s.includesByName()
	var (
		val     cty.Value
		reasons []string
	)
	if bare, ok := byName[""]; ok && len(byName) == 1 {
		if bare.expose {
			val, reasons = bare.scope.configValue()
		} else {
			val = cty.DynamicVal
			reasons = []string{"the include is not exposed"}
		}
	} else {
		exposed := map[string]cty.Value{}
		for name, inc := range byName {
			if !inc.expose {
				continue
			}
			incVal, incReasons := inc.scope.configValue()
			exposed[name] = incVal
			reasons = append(reasons, incReasons...)
		}
		val = cty.ObjectVal(exposed)
	}
	s.includeVal, s.includeReasons = &val, unique(reasons)
	return val, s.includeReasons
}

// attrRef is an attribute together with the scope that evaluates it.
type attrRef struct {
	scope *scope
	attr  *hclsyntax.Attribute
}

// dependencyBlock is a dependency block after the includes are merged.
type dependencyBlock struct {
	rng        hcl.Range
	configPath *attrRef
	enabled    *attrRef
}

// extraArgsBlock is an extra_arguments block of a terraform block.
type extraArgsBlock struct {
	scope *scope
	block *hclsyntax.Block
}

// config holds the parts of a configuration that the facts come from.
type config struct {
	source *attrRef

	dependencyNames []string
	dependency      map[string]*dependencyBlock

	dependenciesPaths []attrRef

	extraArgNames []string
	extraArgs     map[string]*extraArgsBlock
}

// ownConfig returns the parts that the file of the scope declares.
func (s *scope) ownConfig() *config {
	cfg := &config{
		dependency: map[string]*dependencyBlock{},
		extraArgs:  map[string]*extraArgsBlock{},
	}
	for _, block := range s.file.terraform {
		if source := attr(block, "source"); source != nil {
			cfg.source = &attrRef{scope: s, attr: source}
		}
		for _, nested := range block.Body.Blocks {
			if nested.Type != "extra_arguments" || len(nested.Labels) == 0 {
				continue
			}
			name := nested.Labels[0]
			if _, ok := cfg.extraArgs[name]; !ok {
				cfg.extraArgNames = append(cfg.extraArgNames, name)
			}
			cfg.extraArgs[name] = &extraArgsBlock{scope: s, block: nested}
		}
	}
	for _, block := range s.file.dependency {
		if len(block.Labels) == 0 {
			continue
		}
		name := block.Labels[0]
		dep := &dependencyBlock{rng: block.DefRange()}
		if configPath := attr(block, "config_path"); configPath != nil {
			dep.configPath = &attrRef{scope: s, attr: configPath}
		}
		if enabled := attr(block, "enabled"); enabled != nil {
			dep.enabled = &attrRef{scope: s, attr: enabled}
		}
		if _, ok := cfg.dependency[name]; !ok {
			cfg.dependencyNames = append(cfg.dependencyNames, name)
		}
		cfg.dependency[name] = dep
	}
	for _, block := range s.file.dependencies {
		if paths := attr(block, "paths"); paths != nil {
			cfg.dependenciesPaths = append(cfg.dependenciesPaths, attrRef{scope: s, attr: paths})
		}
	}
	return cfg
}

// mergedConfig returns the parts of the file merged with the parts of its
// includes. The file overrides its includes, and an include overrides the
// includes before it.
func (s *scope) mergedConfig() *config {
	cfg := s.ownConfig()
	for i := len(s.includes) - 1; i >= 0; i-- {
		inc := s.includes[i]
		if inc.strategy == strategyNoMerge {
			continue
		}
		base := inc.scope.ownConfig()
		base.merge(cfg, inc.strategy == strategyDeep)
		cfg = base
	}
	return cfg
}

// merge merges override into cfg.
func (cfg *config) merge(override *config, deep bool) {
	if override.source != nil {
		cfg.source = override.source
	}
	for _, name := range override.extraArgNames {
		if _, ok := cfg.extraArgs[name]; !ok {
			cfg.extraArgNames = append(cfg.extraArgNames, name)
		}
		cfg.extraArgs[name] = override.extraArgs[name]
	}
	for _, name := range override.dependencyNames {
		dep := override.dependency[name]
		existing, ok := cfg.dependency[name]
		if !ok {
			cfg.dependencyNames = append(cfg.dependencyNames, name)
			cfg.dependency[name] = dep
			continue
		}
		if !deep {
			cfg.dependency[name] = dep
			continue
		}
		merged := *existing
		if dep.configPath != nil {
			merged.configPath = dep.configPath
		}
		if dep.enabled != nil {
			merged.enabled = dep.enabled
		}
		cfg.dependency[name] = &merged
	}
	cfg.dependenciesPaths = append(cfg.dependenciesPaths, override.dependenciesPaths...)
}

// resolve returns the directory of the module that the dependency block
// refers to, and if the block is enabled. A relative path is taken as
// relative to basedir.
func (dep *dependencyBlock) resolve(name, basedir string) (string, bool, error) {
	what := "dependency." + name
	if dep.enabled != nil {
		enabled, err := dep.enabled.scope.needBool(dep.enabled.attr, what+".enabled")
		if err != nil {
			return "", false, err
		}
		if !enabled {
			return "", false, nil
		}
	}
	if dep.configPath == nil {
		return "", false, errors.E(dep.rng, "%s has no config_path", what)
	}
	path, err := dep.configPath.scope.needString(dep.configPath.attr, what+".config_path")
	if err != nil {
		return "", false, err
	}
	return moduleDir(resolvePath(basedir, path)), true, nil
}

// moduleDir returns the directory of the module at path, which is either the
// directory or the configuration file of the module.
func moduleDir(path string) string {
	base := filepath.Base(path)
	for _, name := range DefaultConfigNames {
		if base == name && !isDir(path) {
			return filepath.Dir(path)
		}
	}
	if fileExists(path) {
		return filepath.Dir(path)
	}
	return path
}

// trackVarFiles records the var files of the block as read. A relative path
// is taken as relative to basedir.
func (args *extraArgsBlock) trackVarFiles(basedir string) {
	s := args.scope
	for _, name := range []string{"required_var_files", "optional_var_files", "arguments"} {
		attr := attr(args.block, name)
		if attr == nil {
			continue
		}
		val, reasons, _ := s.eval(attr.Expr)
		if val.IsNull() {
			continue
		}
		if !val.IsKnown() {
			s.run.addUndetermined(attr.Expr.Range(), reasons)
			continue
		}
		if !val.CanIterateElements() {
			continue
		}
		for it := val.ElementIterator(); it.Next(); {
			_, elem := it.Element()
			if !elem.IsKnown() {
				if name != "arguments" || mayBeVarFile(elem) {
					s.run.addUndetermined(attr.Expr.Range(), reasons)
				}
				continue
			}
			if elem.IsNull() || elem.Type() != cty.String {
				continue
			}
			path := elem.AsString()
			if name == "arguments" {
				var ok bool
				path, ok = strings.CutPrefix(path, varFileFlag)
				if !ok {
					continue
				}
			}
			s.run.read(resolvePath(basedir, path))
		}
	}
}

// mayBeVarFile tells if an argument that is not known may pass a var file.
func mayBeVarFile(arg cty.Value) bool {
	if arg.Type() != cty.String {
		return arg.Type() == cty.DynamicPseudoType
	}
	prefix := arg.Range().StringPrefix()
	return strings.HasPrefix(varFileFlag, prefix) || strings.HasPrefix(prefix, varFileFlag)
}

// needBool evaluates the expression of attr, which a fact depends on, as a
// boolean.
func (s *scope) needBool(attr *hclsyntax.Attribute, what string) (bool, error) {
	val, err := s.needValue(attr, what)
	if err != nil {
		return false, err
	}
	if val.IsNull() {
		return false, nil
	}
	switch {
	case val.Type() == cty.Bool:
		return val.True(), nil
	case val.Type() == cty.String && val.AsString() == "true":
		return true, nil
	case val.Type() == cty.String && val.AsString() == "false":
		return false, nil
	}
	return false, errors.E(attr.Expr.Range(), "%s must be a boolean", what)
}
