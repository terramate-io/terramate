// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/hashicorp/go-version"
	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// readConfig is a configuration that is read with read_terragrunt_config.
type readConfig struct {
	run  *run
	path string

	// version is the version of the file that is read.
	version fileVersion

	// scope evaluates the configuration. It is nil if the configuration has
	// no value to evaluate. If err is set, it holds what was loaded before
	// the configuration failed to load.
	scope *scope

	loading    bool
	evaluating bool
	evaluated  bool

	// sweepReread is set if the sweep read the file again because its
	// version changed. A version that changes again is not read again.
	sweepReread bool

	val     cty.Value
	reasons []string
	err     error
}

// readConfig records, once for each version of the file, the files that the
// configuration at path reads. Its value is not needed for that, so it is
// only evaluated when it is asked for. Terragrunt reads the file again once a
// command creates or changes it, so it is read again then, unless it is being
// read, which is a cycle.
//
// The sweep reads a file whose version changed at most once more. A command
// that changes the file each time that the sweep runs it would leave another
// version to sweep each time, and Terragrunt, which evaluates the reads
// within each other, fails on such a cycle or does not stop. The files that
// the further versions read are not determined.
func (r *run) readConfig(path string) *readConfig {
	current := versionOf(path)
	existing, ok := r.readConfigs[path]
	if ok && (existing.version == current || existing.loading || existing.evaluating) {
		return existing
	}
	if ok && existing.sweepReread {
		r.addUndetermined(hcl.Range{Filename: path, Start: hcl.InitialPos, End: hcl.InitialPos},
			[]string{fmt.Sprintf("%s changes each time that it is read, so the files "+
				"that its versions read cannot be determined", path)})
		return existing
	}
	read := &readConfig{run: r, path: path, version: current, sweepReread: ok && r.sweeping}
	r.readConfigs[path] = read

	switch filepath.Base(path) {
	case stackFileName, valuesFileName:
		read.evaluated = true
		read.val = cty.DynamicVal
		read.reasons = []string{"the values of Terragrunt Stacks are not known to Terramate"}
		return read
	}

	r.readConfigsToSweep = append(r.readConfigsToSweep, read)
	f, err := r.x.parse(path)
	if err != nil {
		read.err = err
		return read
	}
	// The included files are read too, so the commands that their paths
	// need run, also in the sweep.
	sweepCommands := r.sweepCommands
	r.sweepCommands = true
	defer func() { r.sweepCommands = sweepCommands }()
	s := r.newScope(f, path)
	read.loading = true
	defer func() { read.loading = false }()
	err = s.loadIncludes()
	if err == nil {
		err = s.loadAutoinclude()
	}
	if err == nil {
		err = s.checkFeatureDefaults()
	}
	// If the configuration fails to load, Terragrunt has read the files
	// that it loaded before, and a change to them can make it load. So the
	// scope is kept to sweep them, while the value is the error.
	read.scope, read.err = s, err
	return read
}

// fileVersion tells a version of a file from another, as far as its
// modification time and size do.
type fileVersion struct {
	exists  bool
	modTime int64
	size    int64
}

// versionOf returns the version of the file at path.
func versionOf(path string) fileVersion {
	st, err := os.Stat(path)
	if err != nil {
		return fileVersion{}
	}
	return fileVersion{exists: true, modTime: st.ModTime().UnixNano(), size: st.Size()}
}

// sweep records the files that the configuration and its includes read,
// also if it failed to load. If its includes cannot be determined, the files
// that they read cannot be either.
func (read *readConfig) sweep() {
	if errors.IsKind(read.err, ErrUndetermined) {
		read.run.addUndeterminedErr(read.err)
	}
	if read.scope == nil {
		return
	}
	// read_terragrunt_config evaluates the configuration as a whole.
	scopes, included := read.scope.configScopes()
	for _, sc := range scopes {
		sc.sweep(func(readCall) bool { return true })
	}
	for _, path := range included {
		read.run.read(path)
	}
}

// value returns what read_terragrunt_config returns for the configuration,
// and why parts of it are not known. The configuration is evaluated as a
// whole, once.
func (read *readConfig) value() (cty.Value, []string, error) {
	switch {
	case read.err != nil:
		return cty.DynamicVal, nil, read.err
	case read.evaluated && !read.run.stale(read.reasons):
		return read.val, read.reasons, nil
	case read.evaluating || read.scope == nil || read.path == read.run.original:
		// The configuration reads itself, directly or through other
		// configurations: it is being evaluated, its includes are being
		// loaded while the scope is nil, or it is the configuration of the
		// unit. Terragrunt 1.2.4 fails on the cycle, so that try catches
		// it, and older versions overflow their stack or do not stop.
		return cty.DynamicVal, nil, errors.E("read_terragrunt_config cycle detected: %s reads itself", read.path)
	}
	read.evaluating = true
	if err := read.scope.checkNullConfigPaths(); err != nil {
		read.evaluating = false
		read.err = err
		return cty.DynamicVal, nil, err
	}
	val, reasons, failed := read.scope.readValue()
	read.evaluating = false
	if failed {
		// Terragrunt evaluates the configuration as a whole, and
		// read_terragrunt_config fails if a part of it fails, so that try
		// catches it.
		read.err = errors.E("evaluating the Terragrunt configuration %s: %s",
			read.path, strings.Join(reasons, "; "))
		return cty.DynamicVal, nil, read.err
	}
	read.val, read.reasons = val, reasons
	read.evaluated = true
	return read.val, read.reasons, nil
}

// shallowMergeLevels are the levels of keys that the shallow merge of an
// include merges for the parts of a configuration that it does not replace
// as a whole. The inputs are merged by name, as the blocks with a label are.
// The terraform block is merged by attribute, and its blocks by label.
var shallowMergeLevels = map[string]int{
	"inputs":     1,
	"dependency": 1,
	"generate":   1,
	"terraform":  2,
}

// readValue returns the configuration of the file merged with its includes
// and autoincludes, which is what read_terragrunt_config returns. The locals
// are the ones of the file. It tells if a part of it failed, as evalFailing
// does.
func (s *scope) readValue() (cty.Value, []string, bool) {
	val, reasons, failed := s.configValue()
	vals, mergedReasons, mergedFailed := s.withIncludeValues(val.AsValueMap(), nil)
	reasons, failed = append(reasons, mergedReasons...), failed || mergedFailed
	// The locals of the includes are no part of the value, but Terragrunt
	// evaluates them too. An include that is not merged is not checked, as
	// checkValues has it.
	for _, inc := range s.includes {
		if inc.strategy == strategyNoMerge {
			continue
		}
		for name := range inc.scope.file.locals {
			if l := inc.scope.local(name); l.failed {
				reasons, failed = append(reasons, l.reasons...), true
			}
		}
	}
	return cty.ObjectVal(vals), unique(reasons), failed
}

// withIncludeValues merges vals, which are the values of the file of the
// scope, into the values of its includes, and merges the values of its
// autoinclude into them. If names is not nil, only the attributes and blocks
// with these names are evaluated and merged. The locals are not merged. It
// tells if a value that it merges failed, as evalFailing does.
func (s *scope) withIncludeValues(vals map[string]cty.Value, names map[string]struct{}) (map[string]cty.Value, []string, bool) {
	var (
		reasons []string
		failed  bool
	)
	for i := len(s.includes) - 1; i >= 0; i-- {
		inc := s.includes[i]
		if inc.strategy == strategyNoMerge {
			continue
		}
		included, includedReasons, includedFailed := inc.scope.topValues(names)
		reasons = append(reasons, includedReasons...)
		failed = failed || includedFailed
		included, includedReasons, includedFailed = inc.scope.withAutoincludeValues(included, names)
		reasons = append(reasons, includedReasons...)
		failed = failed || includedFailed
		vals = mergeValues(included, vals, inc.strategy == strategyDeep)
	}
	vals, autoReasons, autoFailed := s.withAutoincludeValues(vals, names)
	return vals, append(reasons, autoReasons...), failed || autoFailed
}

// mergeValue merges the value override of a configuration into the value
// base of a configuration that it includes. The keys of maps are merged for
// the given number of levels, and below that override replaces base. With
// deep, maps are merged on all levels and lists are joined. An override that
// is null keeps base, unless nullElems is set and it is the element of a
// map, which it then replaces.
func mergeValue(base, override cty.Value, levels int, deep, nullElems bool) cty.Value {
	base, _ = base.Unmark()
	override, _ = override.Unmark()
	switch {
	case !override.IsKnown():
		return override
	case override.IsNull():
		return base
	case base.IsNull():
		return override
	}

	baseType, overrideType := base.Type(), override.Type()
	switch {
	case (deep || levels > 0) && isMapLike(overrideType) && (isMapLike(baseType) || !base.IsKnown()):
		if !base.IsKnown() {
			return cty.DynamicVal
		}
		vals := base.AsValueMap()
		if vals == nil {
			vals = map[string]cty.Value{}
		}
		for key, val := range override.AsValueMap() {
			if existing, ok := vals[key]; ok && (!nullElems || !isNull(val)) {
				val = mergeValue(existing, val, levels-1, deep, nullElems)
			}
			vals[key] = val
		}
		return cty.ObjectVal(vals)
	case deep && isListLike(overrideType) && (isListLike(baseType) || !base.IsKnown()):
		if !base.IsKnown() {
			return cty.DynamicVal
		}
		return cty.TupleVal(append(base.AsValueSlice(), override.AsValueSlice()...))
	}
	return override
}

// isNull tells if the value is a known null, whatever its marks.
func isNull(val cty.Value) bool {
	val, _ = val.Unmark()
	return val.IsKnown() && val.IsNull()
}

// configValue returns the configuration of the file as a value. The parts
// that cannot be evaluated are not known. It tells if a part failed, as
// evalFailing does.
func (s *scope) configValue() (cty.Value, []string, bool) {
	if s.configVal != nil && !s.run.stale(s.configReasons) {
		return *s.configVal, s.configReasons, s.configFailed
	}
	if s.evaluatingConfig {
		return cty.DynamicVal, []string{s.file.path + " refers to itself"}, false
	}
	s.evaluatingConfig = true
	defer func() { s.evaluatingConfig = false }()

	vals, reasons, failed := s.bodyValues(s.file.body, true)

	locals := map[string]cty.Value{}
	for name := range s.file.locals {
		l := s.local(name)
		locals[name] = l.val
		reasons = append(reasons, l.reasons...)
		failed = failed || l.failed
	}
	if len(locals) > 0 {
		vals["locals"] = cty.ObjectVal(locals)
	}

	val := cty.ObjectVal(vals)
	s.configVal, s.configReasons, s.configFailed = &val, unique(reasons), failed
	return val, s.configReasons, s.configFailed
}

// configParts are the parts of a configuration that expressions refer to.
type configParts struct {
	// all is set if the configuration is referred to as a whole.
	all bool

	// names are the attributes and blocks that are referred to.
	names map[string]struct{}

	// allLocals is set if the locals are referred to as a whole. Otherwise
	// locals are the ones that are referred to.
	allLocals bool
	locals    map[string]struct{}
}

func newConfigParts() *configParts {
	return &configParts{
		names:  map[string]struct{}{},
		locals: map[string]struct{}{},
	}
}

// add adds the part that the path of attributes into the configuration
// refers to.
func (parts *configParts) add(path []string) {
	switch {
	case len(path) == 0:
		parts.all = true
	case path[0] != "locals":
		parts.names[path[0]] = struct{}{}
	case len(path) == 1:
		parts.allLocals = true
	default:
		parts.locals[path[1]] = struct{}{}
	}
}

// partialConfigValue returns the configuration of the file as a value that
// only holds the given parts. No other part is evaluated. It tells if one of
// the parts failed, as evalFailing does.
func (s *scope) partialConfigValue(parts *configParts) (cty.Value, []string, bool) {
	if parts.all {
		return s.configValue()
	}
	vals := map[string]cty.Value{}
	var (
		reasons []string
		failed  bool
	)
	for name := range parts.names {
		top := s.topValue(name)
		if top.isSet {
			vals[name] = top.val
			reasons = append(reasons, top.reasons...)
			failed = failed || top.failed
		}
	}

	localNames := parts.locals
	if parts.allLocals {
		localNames = map[string]struct{}{}
		for name := range s.file.locals {
			localNames[name] = struct{}{}
		}
	}
	if len(localNames) > 0 {
		locals := map[string]cty.Value{}
		for name := range localNames {
			l := s.local(name)
			if l == nil {
				continue
			}
			locals[name] = l.val
			reasons = append(reasons, l.reasons...)
			failed = failed || l.failed
		}
		vals["locals"] = cty.ObjectVal(locals)
	}
	return cty.ObjectVal(vals), unique(reasons), failed
}

// topValue returns the value of the attribute or of the blocks of the file
// with the given name. It is evaluated once.
func (s *scope) topValue(name string) *topValue {
	if top, ok := s.topVals[name]; ok && !s.run.stale(top.reasons) {
		return top
	}
	vals, reasons, failed := s.namedBodyValues(s.file.body, true, name)
	top := &topValue{reasons: reasons, failed: failed}
	top.val, top.isSet = vals[name]
	if s.topVals == nil {
		s.topVals = map[string]*topValue{}
	}
	s.topVals[name] = top
	return top
}

// topValues returns the values of the attributes and blocks of the file with
// the given names, or of all of them if names is nil. The locals are not
// among them. No other part is evaluated. It tells if one of them failed,
// as evalFailing does.
func (s *scope) topValues(names map[string]struct{}) (map[string]cty.Value, []string, bool) {
	if names == nil {
		return s.bodyValues(s.file.body, true)
	}
	vals := map[string]cty.Value{}
	var (
		reasons []string
		failed  bool
	)
	for name := range names {
		top := s.topValue(name)
		if top.isSet {
			vals[name] = top.val
			reasons = append(reasons, top.reasons...)
			failed = failed || top.failed
		}
	}
	return vals, reasons, failed
}

// bodyValues returns the values of the attributes and blocks of body. Blocks
// without labels are objects, blocks with labels are objects by their first
// label. A dependency block has outputs and inputs, which are not known. It
// tells if a value failed, as evalFailing does.
func (s *scope) bodyValues(body *hclsyntax.Body, top bool) (map[string]cty.Value, []string, bool) {
	return s.namedBodyValues(body, top, "")
}

// namedBodyValues does what bodyValues does. If only is not empty, it only
// evaluates the attribute or the blocks with that name.
func (s *scope) namedBodyValues(body *hclsyntax.Body, top bool, only string) (map[string]cty.Value, []string, bool) {
	vals := map[string]cty.Value{}
	var (
		reasons []string
		failed  bool
	)
	for _, attr := range sortedAttrs(body) {
		if only != "" && attr.Name != only {
			continue
		}
		val, valReasons, _, valFailed := s.evalFailing(attr.Expr)
		vals[attr.Name] = val
		reasons = append(reasons, valReasons...)
		failed = failed || valFailed
	}

	blocks := map[string]map[string]cty.Value{}
	for _, block := range body.Blocks {
		if top && (block.Type == "locals" || block.Type == "include") {
			continue
		}
		if only != "" && block.Type != only {
			continue
		}
		blockVals, blockReasons, blockFailed := s.bodyValues(block.Body, false)
		reasons = append(reasons, blockReasons...)
		failed = failed || blockFailed
		if top && block.Type == "dependency" {
			blockVals["outputs"] = cty.DynamicVal
			blockVals["inputs"] = cty.DynamicVal
			reasons = append(reasons, reasonDependency)
		}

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
	return vals, reasons, failed
}

// featureValue returns the value of the variable feature. A feature flag has
// its default value, unless the environment sets it, as Terragrunt 1.2
// evaluates it: the configuration of the unit also has the feature flags of
// the files that it includes and merges, and its own defaults override
// theirs. Another file has its own feature flags. Terragrunt 0.91.3 and
// earlier evaluate another file with the feature flags of the unit over its
// own, which the run does if it is set to. These are the flags of the unit
// with the ones of the files that it merges, which these versions take from
// a first parse of the unit.
func (s *scope) featureValue() (cty.Value, []string) {
	if s.featureVal != nil && !s.run.stale(s.featureReasons) {
		return *s.featureVal, s.featureReasons
	}
	if s.loadingIncludes {
		// Terragrunt evaluates the include blocks before the feature flags.
		// The value is not cached: the flags of the included files are
		// not loaded yet.
		return cty.DynamicVal, []string{"an include block cannot refer to the variable feature"}
	}
	// A value that is evaluated again fails only if it fails again.
	s.featureFailed = false

	var (
		names    []string
		defaults = map[string]cty.Value{}
		reasons  []string
	)
	addDefaults := func(sc *scope) {
		flagNames, flagDefaults, flagReasons, flagsFailed := sc.featureDefaults()
		// Terragrunt fails on a default that fails.
		s.featureFailed = s.featureFailed || flagsFailed
		for _, name := range flagNames {
			if _, ok := defaults[name]; !ok {
				names = append(names, name)
			}
			defaults[name] = flagDefaults[name]
		}
		reasons = append(reasons, flagReasons...)
	}
	unit := s.run.unit
	other := unit != nil && s != unit && !s.isAutoinclude
	if other {
		if unit.loadingIncludes {
			s.run.featureBeforeUnitIncludes = true
		}
		if unit.hasFeatures() {
			s.run.othersUseUnitFeatures = true
		}
	}
	for _, sc := range s.featureScopes() {
		addDefaults(sc)
	}
	if other && s.run.unitFeatures {
		for _, sc := range s.run.unitFeatureScopes() {
			addDefaults(sc)
		}
	}

	values := map[string]cty.Value{}
	for _, name := range names {
		values[name] = defaults[name]
	}
	// Terragrunt fails on feature flags of the environment that it cannot
	// take.
	set, err := s.run.featureFlags()
	if err != nil {
		val := cty.DynamicVal
		s.featureVal, s.featureReasons, s.featureFailed = &val, []string{err.Error()}, true
		return val, s.featureReasons
	}
	for _, flag := range set {
		def, declared := defaults[flag.name]
		val, reason := flagValue(flag, def, declared)
		if reason != "" {
			reasons = append(reasons, reason)
			s.featureFailed = true
		}
		values[flag.name] = val
	}

	features := map[string]cty.Value{}
	for name, val := range values {
		features[name] = cty.ObjectVal(map[string]cty.Value{
			"name":  cty.StringVal(name),
			"value": val,
		})
	}
	val := cty.ObjectVal(features)
	s.featureVal, s.featureReasons = &val, unique(reasons)
	return val, s.featureReasons
}

// featureScopes returns the scopes whose feature flags the configuration
// has: the files that it includes and merges, in the order of the include
// blocks, and then its own file, whose flags win. An included file has only
// its own.
func (s *scope) featureScopes() []*scope {
	var scopes []*scope
	if s.includedBy == nil {
		for _, inc := range s.includes {
			if inc.strategy != strategyNoMerge {
				scopes = append(scopes, inc.scope)
			}
		}
	}
	return append(scopes, s)
}

// unitFeatureScopes returns the scopes whose feature flags Terragrunt 0.91.3
// and earlier take as the ones of the unit: the ones of the first parse of
// the unit if the run has them, and otherwise the ones of the unit, which
// are the same if no file evaluates the variable feature before the includes
// of the unit are loaded.
func (r *run) unitFeatureScopes() []*scope {
	if r.firstParseIncludes == nil {
		return r.unit.featureScopes()
	}
	if r.firstParseScopes == nil {
		for _, inc := range r.firstParseIncludes {
			f, err := r.x.parse(inc.path)
			if err != nil {
				// The first parse loaded the file.
				continue
			}
			r.read(inc.path)
			sc := r.newScope(f, r.unit.cfgPath)
			sc.includedBy = &include{name: inc.name, path: inc.path, strategy: inc.strategy, scope: sc}
			r.firstParseScopes = append(r.firstParseScopes, sc)
		}
		r.firstParseScopes = append(r.firstParseScopes, r.unit)
	}
	return r.firstParseScopes
}

// mergedIncludes returns the includes that the configuration merges, in the
// order of the include blocks.
func (s *scope) mergedIncludes() []include {
	var includes []include
	for _, inc := range s.includes {
		if inc.strategy != strategyNoMerge {
			includes = append(includes, include{name: inc.name, path: inc.path, strategy: inc.strategy})
		}
	}
	if includes == nil {
		includes = []include{}
	}
	return includes
}

// hasFeatures tells if the configuration has feature flags, its own or the
// ones of a file that it includes and merges.
func (s *scope) hasFeatures() bool {
	for _, sc := range s.featureScopes() {
		if len(sc.file.features) > 0 {
			return true
		}
	}
	return false
}

// checkFeatureDefaults fails if a feature flag of the configuration, or of a
// file that it includes and merges, has no default. Terragrunt fails on it,
// whether or not a value refers to the flag, also in try, and also if the
// environment sets the flag.
func (s *scope) checkFeatureDefaults() error {
	scopes := []*scope{s}
	for _, inc := range s.includes {
		if inc.strategy != strategyNoMerge {
			scopes = append(scopes, inc.scope)
		}
	}
	for _, sc := range scopes {
		for _, block := range sc.file.features {
			if len(block.Labels) > 0 && attr(block, "default") == nil {
				return errors.E(block.DefRange(), "the feature flag %s has no default", block.Labels[0])
			}
		}
	}
	return nil
}

// featureDefaults returns the default values of the feature flags of the
// file, in the order of the file. It tells if a default failed, as
// evalFailing does.
func (s *scope) featureDefaults() ([]string, map[string]cty.Value, []string, bool) {
	if s.evaluatingFeature {
		// Terragrunt evaluates the defaults without the variable feature,
		// and fails on a default that refers to it.
		return nil, nil, []string{"the default of a feature flag refers to the variable feature"}, true
	}
	s.evaluatingFeature = true
	defer func() { s.evaluatingFeature = false }()

	var (
		names   []string
		reasons []string
		failed  bool
	)
	defaults := map[string]cty.Value{}
	for _, block := range s.file.features {
		if len(block.Labels) == 0 {
			continue
		}
		name := block.Labels[0]
		val := cty.DynamicVal
		if def := attr(block, "default"); def != nil {
			var (
				defReasons []string
				defFailed  bool
			)
			val, defReasons, _, defFailed = s.evalFailing(def.Expr)
			reasons = append(reasons, defReasons...)
			failed = failed || defFailed
		} else {
			reasons = append(reasons, "the feature flag "+name+" has no default")
		}
		if _, ok := defaults[name]; !ok {
			names = append(names, name)
		}
		defaults[name] = val
	}
	return names, defaults, reasons, failed
}

// flagValue returns the value of a feature flag that the environment sets.
// Terragrunt takes the value as a bool if the default of the flag is a bool,
// and as a string otherwise.
func flagValue(flag envFeature, def cty.Value, declared bool) (cty.Value, string) {
	if !declared {
		return cty.StringVal(flag.value), ""
	}
	switch def.Type() {
	case cty.DynamicPseudoType:
		// The reason why the default is not known is already recorded.
		return cty.DynamicVal, ""
	case cty.Bool:
		b, err := strconv.ParseBool(flag.value)
		if err != nil {
			return cty.DynamicVal, fmt.Sprintf("%s sets the feature flag %s, whose default is a bool, to %q",
				flag.env, flag.name, flag.value)
		}
		return cty.BoolVal(b), ""
	default:
		return cty.StringVal(flag.value), ""
	}
}

// Environment variables that set feature flags, as KEY=VALUE pairs separated
// by commas. A flag that the deprecated one sets overrides the other one.
const (
	envFeatureVar        = "TG_FEATURE"
	envFeatureDeprecated = "TERRAGRUNT_FEATURE"
)

// envFeature is a feature flag that the environment sets.
type envFeature struct {
	env   string
	name  string
	value string
}

// featureFlagOption is the option of the command line of Terragrunt that sets
// a feature flag.
const featureFlagOption = "--feature"

// featureFlags returns the feature flags that the command line or the
// environment sets, in the order that Terragrunt applies them. Since
// Terragrunt 0.88.0, the environment is ignored if the command line sets
// any. Terragrunt 0.82.0 applies the ones of the environment first, and the
// ones of the command line over them, which mergeEnvFeatures selects.
func (r *run) featureFlags() ([]envFeature, error) {
	if len(r.env.Features) == 0 {
		return r.envFeatureFlags()
	}
	// The environment is looked up either way, since Terragrunt 0.82.0
	// takes it.
	envFlags, envErr := r.envFeatureFlags()
	if len(envFlags) > 0 || envErr != nil {
		r.envFeaturesIgnored = true
	}
	var flags []envFeature
	if r.mergeEnvFeatures {
		if envErr != nil {
			return nil, envErr
		}
		flags = envFlags
	}
	for _, entry := range r.env.Features {
		flag, err := parseFeature(featureFlagOption, entry)
		if err != nil {
			return nil, err
		}
		flags = append(flags, flag)
	}
	return flags, nil
}

// envFeatureFlags returns the feature flags that the environment sets, in
// the order that Terragrunt applies them.
func (r *run) envFeatureFlags() ([]envFeature, error) {
	var flags []envFeature
	for _, env := range []string{envFeatureVar, envFeatureDeprecated} {
		val, ok := r.lookupEnv(env)
		if !ok || val == "" {
			continue
		}
		for _, entry := range strings.Split(val, ",") {
			flag, err := parseFeature(env, entry)
			if err != nil {
				return nil, err
			}
			flags = append(flags, flag)
		}
	}
	return flags, nil
}

// parseFeature parses a feature flag that from sets as KEY=VALUE.
func parseFeature(from, entry string) (envFeature, error) {
	parts := strings.Split(entry, "=")
	if len(parts) != 2 {
		return envFeature{}, errors.E("%s is not a list of KEY=VALUE pairs, so Terragrunt does not run", from)
	}
	return envFeature{
		env:   from,
		name:  strings.TrimSpace(parts[0]),
		value: strings.TrimSpace(parts[1]),
	}, nil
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
