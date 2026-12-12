// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"path/filepath"
	"slices"

	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
)

// autoincludeFileName is the file that Terragrunt merges into each
// configuration of its directory: a unit, a file that a unit includes, and a
// file that read_terragrunt_config reads. The stack generate command writes it
// from the autoinclude block of a unit.
//
// Terragrunt does so since version 1.1.0. The file is evaluated as a
// configuration of its own, with the functions of the configuration that it
// is merged into, and its includes are merged into it. It is merged last with
// the shallow merge strategy, so it overrides the configuration. Its locals
// are its own. The files that its includes include are not merged into it.
//
// Older versions ignore the file. A configuration that has one is evaluated
// both ways, so that a change that changes it in either version changes it.
const autoincludeFileName = "terragrunt.autoinclude.hcl"

// loadAutoinclude loads the autoinclude file of the directory of the file of
// the scope. If there is none, it is recorded as absent: adding it changes
// the configuration. A run that ignores the autoinclude files loads none.
func (s *scope) loadAutoinclude() error {
	if s.run.ignoreAutoinclude {
		return nil
	}
	path := filepath.Join(filepath.Dir(s.file.path), autoincludeFileName)
	if path == s.file.path {
		// read_terragrunt_config reads the autoinclude file itself.
		return nil
	}
	if !fileExists(path) {
		s.run.absent[path] = struct{}{}
		return nil
	}
	// Older versions ignore the file, also when it is not valid.
	s.run.autoincluded = true
	f, err := s.run.x.parse(path)
	if err != nil {
		s.notLoaded = append(s.notLoaded, path)
		return errors.E(err, "reading the autoinclude configuration %s", path)
	}
	auto := s.run.newScope(f, s.cfgPath)
	auto.isAutoinclude = true
	// The autoinclude is kept if its includes fail to load, so that the
	// files that are loaded are swept.
	s.autoinclude = auto
	return auto.loadIncludes()
}

// mergeAutoinclude merges the autoinclude of the scope into cfg, which is
// the configuration of the scope. The autoinclude overrides it.
func (cfg *config) mergeAutoinclude(s *scope) {
	if s.autoinclude != nil {
		cfg.merge(s.autoinclude.mergedConfig(), false)
	}
}

// withAutoincludeValues merges the values of the autoinclude of the scope,
// merged with its includes, into vals, which are the values of the
// configuration of the scope. If names is not nil, only the attributes and
// blocks with these names are evaluated and merged, so that a command in
// another part does not run. The locals of the autoinclude are its own, so
// they are not merged. It tells if a value of the autoinclude failed, as
// evalFailing does.
func (s *scope) withAutoincludeValues(vals map[string]cty.Value, names map[string]struct{}) (map[string]cty.Value, []string, bool) {
	auto := s.autoinclude
	if auto == nil {
		return vals, nil, false
	}
	autoVals, reasons, failed := auto.topValues(names)
	autoVals, includedReasons, includedFailed := auto.withIncludeValues(autoVals, names)
	return mergeValues(vals, autoVals, false), unique(append(reasons, includedReasons...)), failed || includedFailed
}

// exposedValue returns the configuration of the file of the scope as an
// include exposes it, with only the given parts. The autoinclude of the
// file is merged into it, as Terragrunt 1.1.0 and later do. It tells if a
// part failed, as evalFailing does.
func (s *scope) exposedValue(parts *configParts) (cty.Value, []string, bool) {
	val, reasons, failed := s.partialConfigValue(parts)
	if s.autoinclude == nil || !val.IsKnown() {
		return val, reasons, failed
	}
	var names map[string]struct{}
	if !parts.all {
		names = parts.names
	}
	vals, autoReasons, autoFailed := s.withAutoincludeValues(val.AsValueMap(), names)
	return cty.ObjectVal(vals), unique(append(reasons, autoReasons...)), failed || autoFailed
}

// mergeValues merges the values override of the attributes and blocks of a
// configuration into the values base of a configuration that it includes.
func mergeValues(base, override map[string]cty.Value, deep bool) map[string]cty.Value {
	vals := make(map[string]cty.Value, len(base)+len(override))
	for name, val := range override {
		vals[name] = val
	}
	for name, baseVal := range base {
		overrideVal, ok := vals[name]
		if !ok {
			vals[name] = baseVal
			continue
		}
		// The paths of the dependencies blocks are always joined. An
		// attribute that is null is not set, but the inputs are a map,
		// where null is a value like any other.
		mergeDeep := deep || name == "dependencies"
		vals[name] = mergeValue(baseVal, overrideVal, shallowMergeLevels[name], mergeDeep, name == "inputs")
	}
	return vals
}

// configScopes returns the scopes of the files that make up the
// configuration: the file of the scope, its includes, and their autoincludes
// with their includes. It also returns the files that are included, which
// are parts of the configuration, and the ones that failed to load.
func (s *scope) configScopes() ([]*scope, []string) {
	scopes := []*scope{s}
	included := slices.Clone(s.notLoaded)
	for _, inc := range s.includes {
		included = append(included, inc.path)
		included = append(included, inc.scope.notLoaded...)
		scopes = append(scopes, inc.scope)
	}
	for _, sc := range slices.Clone(scopes) {
		auto := sc.autoinclude
		if auto == nil {
			continue
		}
		included = append(included, auto.file.path)
		included = append(included, auto.notLoaded...)
		scopes = append(scopes, auto)
		for _, inc := range auto.includes {
			included = append(included, inc.path)
			scopes = append(scopes, inc.scope)
		}
	}
	return scopes, included
}
