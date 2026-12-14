// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// The merge strategies of an include block.
const (
	strategyNoMerge = "no_merge"
	strategyShallow = "shallow"
	strategyDeep    = "deep"
)

// varFileFlags are the spellings of the flag that passes a var file in the
// arguments of an extra_arguments block. OpenTofu and Terraform take a flag
// with one or two dashes, and its value after "=" or in the next argument.
var varFileFlags = []string{"-var-file", "--var-file"}

// include is an evaluated include block.
type include struct {
	// name is the label of the block. It is empty for a block without label.
	name string

	// path is the included file.
	path string

	expose   bool
	strategy string

	// exposeReasons tell why it is not known if the include is exposed.
	// They are nil if it is known.
	exposeReasons []string

	// scope evaluates the included file for the including configuration.
	scope *scope
}

// loadIncludes evaluates the include blocks of the file.
//
// Terragrunt evaluates them without an IAM role to find the role of the
// configuration, which an include can set, and then again with the role. If
// a block calls AWS, they are evaluated twice too.
func (s *scope) loadIncludes() error {
	if err := s.evalIncludes(); err != nil || !s.awsInIncludes {
		return err
	}
	// The role is evaluated again when it is needed, with the autoinclude
	// file, which is loaded after the includes.
	defer func() { s.role = nil }()
	role, reasons, err := s.iamRole()
	switch {
	case err != nil:
		return err
	case len(reasons) > 0:
		return errors.E(ErrUndetermined, s.file.includes[0].DefRange(),
			"the IAM role for the include blocks is not known: %s", strings.Join(reasons, "; "))
	case role.arn == "":
		return nil
	}
	// The files of the first evaluation can set the role.
	for _, inc := range s.includes {
		s.run.read(inc.path)
	}
	s.includes, s.notLoaded = nil, nil
	s.locals = map[string]*local{}
	return s.evalIncludes()
}

// evalIncludes evaluates the include blocks once.
func (s *scope) evalIncludes() error {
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
			expose, isSet, failed, err := s.needOptionalBoolFailing(exposeAttr, "include.expose")
			switch {
			case failed:
				return failure(err)
			case errors.IsKind(err, ErrUndetermined):
				// Whether the include is exposed changes no fact, only
				// the values of the variable include, which are then not
				// known.
				inc.exposeReasons = []string{undeterminedOf(err).Reason}
			case err != nil:
				return err
			}
			inc.expose = isSet && expose
		}
		if strategyAttr := attr(block, "merge_strategy"); strategyAttr != nil {
			strategy, isSet, err := s.needOptionalString(strategyAttr, "include.merge_strategy")
			if err != nil {
				return err
			}
			if isSet {
				inc.strategy = strategy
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
			s.notLoaded = append(s.notLoaded, inc.path)
			return errors.E(err, pathAttr.Expr.Range(), "reading the included configuration %s", inc.path)
		}
		if len(included.includes) > 0 {
			s.notLoaded = append(s.notLoaded, inc.path)
			return errors.E(included.includes[0].DefRange(),
				"%s is included by %s and includes a configuration itself, but Terragrunt allows only one level of includes",
				inc.path, s.file.path)
		}
		inc.scope = s.run.newScope(included, s.cfgPath)
		inc.scope.includedBy = inc
		// The include is kept if its autoinclude fails to load, so that
		// the files that are loaded are swept.
		s.includes = append(s.includes, inc)
		if !s.isAutoinclude {
			if err := inc.scope.loadAutoinclude(); err != nil {
				return err
			}
		}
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
// to the exposed includes. It holds the parts that the references refs to
// the variable name, so that nothing else of the includes is evaluated. It
// tells if a part failed, as evalFailing does.
func (s *scope) includeValue(refs []hcl.Traversal) (cty.Value, []string, bool) {
	if s.includedBy != nil {
		return cty.DynamicVal, []string{"an included configuration has no includes"}, false
	}
	if s.loadingIncludes {
		return cty.DynamicVal, []string{"an include block cannot refer to an include"}, false
	}

	byName := s.includesByName()
	bare, isBare := byName[""]
	isBare = isBare && len(byName) == 1

	// The parts by the name of the include. An include without label has no
	// name in a reference.
	parts := map[string]*configParts{}
	for _, ref := range refs {
		path := attrPath(ref)
		names := []string{""}
		switch {
		case isBare:
		case len(path) == 0:
			// A reference to all includes.
			names = names[:0]
			for name := range byName {
				names = append(names, name)
			}
		default:
			names[0], path = path[0], path[1:]
		}
		for _, name := range names {
			if parts[name] == nil {
				parts[name] = newConfigParts()
			}
			parts[name].add(path)
		}
	}

	if isBare {
		if bare.exposeReasons != nil {
			return cty.DynamicVal, bare.exposeReasons, false
		}
		if !bare.expose {
			// Terragrunt sets the variable to null, so that a reference
			// to a value of the include fails, as it does in Terragrunt.
			return cty.NullVal(cty.DynamicPseudoType), nil, false
		}
		return bare.scope.exposedValue(parts[""])
	}
	exposed := map[string]cty.Value{}
	var (
		reasons []string
		failed  bool
	)
	for name, incParts := range parts {
		inc, ok := byName[name]
		if ok && inc.exposeReasons != nil {
			exposed[name] = cty.DynamicVal
			reasons = append(reasons, inc.exposeReasons...)
			continue
		}
		if !ok || !inc.expose {
			continue
		}
		val, valReasons, valFailed := inc.scope.exposedValue(incParts)
		exposed[name] = val
		reasons = append(reasons, valReasons...)
		failed = failed || valFailed
	}
	return cty.ObjectVal(exposed), unique(reasons), failed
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

	// configPathBlock is the block that sets configPath.
	configPathBlock *hclsyntax.Block

	// enabled is the attribute of the block, followed by the ones of the
	// blocks that it is deep merged into. The first one that is not null
	// counts.
	enabled []*attrRef
}

// blockRef is a block together with the scope that evaluates it.
type blockRef struct {
	scope *scope
	block *hclsyntax.Block
}

// extraArgsBlock is an extra_arguments block of a terraform block.
type extraArgsBlock struct {
	scope *scope
	block *hclsyntax.Block
}

// config holds the parts of a configuration that the facts come from.
type config struct {
	// sources are the sources of the terraform blocks. The first one that is
	// not null is the source of the module.
	sources []*attrRef

	dependencyNames []string
	dependency      map[string]*dependencyBlock

	dependenciesPaths []attrRef

	// deepMerged are the dependency blocks that set config_path and that
	// a deep merge merges into a block of the same name, unless a shallow
	// merge replaced them since, as the autoinclude file does.
	deepMerged []blockRef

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
			cfg.sources = append([]*attrRef{{scope: s, attr: source}}, cfg.sources...)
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
			dep.configPathBlock = block
		}
		if enabled := attr(block, "enabled"); enabled != nil {
			dep.enabled = []*attrRef{{scope: s, attr: enabled}}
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
// includes before it. An autoinclude overrides the file that it is merged
// into.
func (s *scope) mergedConfig() *config {
	cfg := s.ownConfig()
	for i := len(s.includes) - 1; i >= 0; i-- {
		inc := s.includes[i]
		if inc.strategy == strategyNoMerge {
			continue
		}
		base := inc.scope.ownConfig()
		base.mergeAutoinclude(inc.scope)
		base.merge(cfg, inc.strategy == strategyDeep)
		cfg = base
	}
	cfg.mergeAutoinclude(s)
	return cfg
}

// checkNullConfigPaths returns an error if a dependency block of the file,
// or of an include that is merged into it, sets config_path to null without
// disabling itself. It checks a configuration that read_terragrunt_config
// reads: Terragrunt fails to read such a configuration, whatever the blocks
// it is merged with say. A block whose values cannot be determined is left
// to the evaluation of the dependencies.
func (s *scope) checkNullConfigPaths() error {
	scopes := []*scope{s}
	for _, inc := range s.includes {
		if inc.strategy != strategyNoMerge {
			scopes = append(scopes, inc.scope)
		}
	}
	for _, s := range scopes {
		for _, block := range s.file.dependency {
			if err := s.checkNullConfigPath(block); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkNullConfigPaths returns an error if a dependency block of a unit sets
// config_path to null without disabling itself, and a deep merge merges it
// into a block of the same name. Before 1.2.4, Terragrunt fails to deep
// merge a config_path that is null. Since then, it rejects any block that
// sets config_path to null without disabling itself.
//
// A block that sets config_path to null, and that no deep merge merges, is
// a dependency that is not enabled: Terragrunt before 1.2.4 loads the unit
// without it.
func (cfg *config) checkNullConfigPaths() error {
	for _, ref := range cfg.deepMerged {
		if err := ref.scope.checkNullConfigPath(ref.block); err != nil {
			return err
		}
	}
	return nil
}

// checkNullConfigPath returns an error if the dependency block sets
// config_path to null without disabling itself.
func (s *scope) checkNullConfigPath(block *hclsyntax.Block) error {
	configPath := attr(block, "config_path")
	if configPath == nil || len(block.Labels) == 0 {
		return nil
	}
	val, _, diags := s.eval(configPath.Expr)
	val, _ = val.Unmark()
	if diags.HasErrors() || !val.IsKnown() || !val.IsNull() {
		return nil
	}
	what := "dependency." + block.Labels[0]
	if enabled := attr(block, "enabled"); enabled != nil {
		on, isSet, err := s.needOptionalBool(enabled, what+".enabled")
		if err != nil || (isSet && !on) {
			return nil
		}
	}
	return errors.E(configPath.Expr.Range(),
		"%s sets config_path to null; set it to a path, or set enabled to false", what)
}

// merge merges override into cfg.
func (cfg *config) merge(override *config, deep bool) {
	cfg.sources = append(override.sources[:len(override.sources):len(override.sources)], cfg.sources...)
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
			// The block replaces the one that the deep merges made,
			// so only the block that is left counts, as in 1.2.4.
			cfg.deepMerged = slices.DeleteFunc(cfg.deepMerged, func(ref blockRef) bool {
				return ref.block.Labels[0] == name
			})
			cfg.dependency[name] = dep
			continue
		}
		merged := *existing
		if dep.configPath != nil {
			merged.configPath = dep.configPath
			merged.configPathBlock = dep.configPathBlock
			cfg.deepMerged = append(cfg.deepMerged, blockRef{scope: dep.configPath.scope, block: dep.configPathBlock})
		}
		// An enabled that is null is not set, so the one of the included
		// block counts. Only the value tells, so both are kept.
		merged.enabled = slices.Concat(dep.enabled, existing.enabled)
		cfg.dependency[name] = &merged
	}
	cfg.dependenciesPaths = append(cfg.dependenciesPaths, override.dependenciesPaths...)
	cfg.deepMerged = append(cfg.deepMerged, override.deepMerged...)
}

// resolveSource returns the source of the module, and if there is one. A
// source that is null is not set, so the source that it overrides counts.
// If the source cannot be determined, it tells if its evaluation failed, as
// evalFailing does.
func (cfg *config) resolveSource() (source string, isSet, failed bool, err error) {
	for _, ref := range cfg.sources {
		source, isSet, failed, err = ref.scope.needOptionalStringFailing(ref.attr, "terraform.source")
		if err != nil || isSet {
			return source, isSet, failed, err
		}
	}
	return "", false, false, nil
}

// resolve returns the directory of the module that the dependency block
// refers to, and if the block is enabled. A relative path is taken as
// relative to basedir.
//
// A block whose config_path is null is not enabled, whatever its enabled
// says: Terragrunt before 1.2.4 loads the unit without the dependency, and
// since 1.2.4 it rejects the unit. The warning tells about such a block,
// unless the block is disabled anyway. Its outputs are not known, as the
// ones of any dependency.
func (dep *dependencyBlock) resolve(name, basedir string) (dir string, enabled bool, warn *Warning, err error) {
	what := "dependency." + name
	enabled, err = dep.isEnabled(what)
	if err != nil && !errors.IsKind(err, ErrUndetermined) {
		return "", false, nil, err
	}
	var (
		path      string
		isSet     bool
		pathErr   error
		pathFails bool
	)
	if dep.configPath != nil {
		path, isSet, pathFails, pathErr = dep.configPath.scope.needOptionalStringFailing(
			dep.configPath.attr, what+".config_path")
		if pathFails {
			// Terragrunt fails on it, also in a disabled block.
			return "", false, nil, failure(pathErr)
		}
	}
	switch {
	case err == nil && !enabled:
		return "", false, nil, nil
	case dep.configPath == nil:
		if err != nil {
			return "", false, nil, err
		}
		return "", false, nil, errors.E(dep.rng, "%s has no config_path", what)
	case pathErr == nil && !isSet:
		return "", false, &Warning{
			Range: dep.configPath.attr.Expr.Range(),
			Message: fmt.Sprintf("dependency %q sets config_path to null; Terramate takes it as disabled, "+
				"but Terragrunt 1.2.4 and later reject this. "+
				"Set enabled = false to keep it working with every version.", name),
		}, nil
	case err != nil:
		// Whether the block is enabled cannot be determined.
		return "", false, nil, err
	case pathErr != nil:
		return "", false, nil, pathErr
	}
	return moduleDir(resolvePath(basedir, path)), true, nil, nil
}

// isEnabled tells if the dependency block is enabled. The first enabled of
// the merged blocks that is not null counts. An enabled on which Terragrunt
// fails is an error that is not of kind ErrUndetermined.
func (dep *dependencyBlock) isEnabled(what string) (bool, error) {
	for _, ref := range dep.enabled {
		enabled, isSet, failed, err := ref.scope.needOptionalBoolFailing(ref.attr, what+".enabled")
		if failed {
			return false, failure(err)
		}
		if err != nil {
			return false, err
		}
		if isSet {
			return enabled, nil
		}
	}
	return true, nil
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
		val, _ = val.UnmarkDeep()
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
		// pathIsNext tells that the last argument was the var file flag
		// without a value, so the next argument is the path.
		pathIsNext := false
		for it := val.ElementIterator(); it.Next(); {
			_, elem := it.Element()
			isPath := name != "arguments" || pathIsNext
			pathIsNext = false
			if !elem.IsKnown() {
				if isPath || mayBeVarFile(elem) {
					s.run.addUndetermined(attr.Expr.Range(), reasons)
				}
				continue
			}
			if elem.IsNull() || elem.Type() != cty.String {
				continue
			}
			path := elem.AsString()
			if !isPath {
				flag, value, hasValue := strings.Cut(path, "=")
				if !slices.Contains(varFileFlags, flag) {
					continue
				}
				if !hasValue {
					pathIsNext = true
					continue
				}
				path = value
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
	for _, flag := range varFileFlags {
		if strings.HasPrefix(flag, prefix) || strings.HasPrefix(prefix, flag) {
			return true
		}
	}
	return false
}

// needOptionalBool evaluates the expression of attr, which a fact depends
// on, as a boolean, and tells if it is set. An attribute that is null is not
// set.
func (s *scope) needOptionalBool(attr *hclsyntax.Attribute, what string) (val, isSet bool, err error) {
	val, isSet, _, err = s.needOptionalBoolFailing(attr, what)
	return val, isSet, err
}

// needOptionalBoolFailing does what needOptionalBool does, and tells if the
// evaluation failed, as evalFailing does.
func (s *scope) needOptionalBoolFailing(attr *hclsyntax.Attribute, what string) (val, isSet, failed bool, err error) {
	value, failed, err := s.needValueFailing(attr, what)
	if err != nil {
		return false, false, failed, err
	}
	if value.IsNull() {
		return false, false, false, nil
	}
	// Terragrunt decodes the attribute as a boolean, which converts a
	// string as HCL does: "true" and "1", "false" and "0".
	b, convErr := convert.Convert(value, cty.Bool)
	if convErr != nil || b.IsNull() || !b.IsKnown() {
		return false, false, false, errors.E(attr.Expr.Range(), "%s must be a boolean", what)
	}
	return b.True(), true, false, nil
}
