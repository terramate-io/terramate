// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// DefaultConfigNames are the file names of a Terragrunt configuration, in
// lookup order.
var DefaultConfigNames = []string{"terragrunt.hcl", "terragrunt.hcl.json"}

// Facts are what Terramate needs to know about a Terragrunt configuration.
// All paths are absolute and clean host paths.
type Facts struct {
	// IsModule tells if the configuration has a terraform source after its
	// includes are merged. The other fields are only set for a module.
	IsModule bool

	// Source is the terraform source of the module, as it is written in the
	// configuration.
	Source string

	// Dependencies are the directories of the enabled dependency blocks.
	Dependencies []string

	// DependenciesPaths are the directories listed in dependencies.paths.
	DependenciesPaths []string

	// Includes are the included configuration files.
	Includes []string

	// Reads are the files and directories that the configuration reads,
	// locates or passes as var files. A path is listed whether or not it
	// exists.
	Reads []string

	// Undetermined are the reads whose path could not be determined.
	Undetermined []Undetermined
}

// Undetermined is a read whose path could not be determined.
type Undetermined struct {
	// Range is where the read is in the configuration.
	Range hcl.Range

	// Reason tells why the path is not known.
	Reason string
}

// Extractor reads Terragrunt configurations. It parses each file once, as
// long as the file does not change, and is safe for concurrent use.
type Extractor struct {
	files     sync.Map // path -> *fileEntry
	tofuFuncs sync.Map // directory -> *hcl.EvalContext
	repoRoots sync.Map // directory -> string
	cmds      cmdCache
}

// New returns a new Extractor.
func New() *Extractor {
	return &Extractor{}
}

// Load reads the configuration file at the absolute path cfgfile.
func (x *Extractor) Load(cfgfile string) (*Facts, error) {
	cfgfile = filepath.Clean(cfgfile)
	f, err := x.parse(cfgfile)
	if err != nil {
		return nil, err
	}

	r := &run{
		x:           x,
		original:    cfgfile,
		reads:       map[string]struct{}{},
		readConfigs: map[string]*readConfig{},
	}
	child := r.newScope(f, cfgfile)
	if err := child.loadIncludes(); err != nil {
		return nil, err
	}

	merged := child.mergedConfig()
	if merged.source == nil {
		return &Facts{}, nil
	}

	facts := &Facts{IsModule: true}
	facts.Source, err = merged.source.scope.needString(merged.source.attr, "terraform.source")
	if err != nil {
		return nil, err
	}

	basedir := filepath.Dir(cfgfile)
	for _, name := range merged.dependencyNames {
		dep := merged.dependency[name]
		dir, enabled, err := dep.resolve(name, basedir)
		if err != nil {
			return nil, err
		}
		if enabled {
			facts.Dependencies = append(facts.Dependencies, dir)
		}
	}
	for _, paths := range merged.dependenciesPaths {
		dirs, err := paths.scope.needStrings(paths.attr, "dependencies.paths")
		if err != nil {
			return nil, err
		}
		for _, dir := range dirs {
			facts.DependenciesPaths = append(facts.DependenciesPaths, resolvePath(basedir, dir))
		}
	}

	for _, name := range merged.extraArgNames {
		merged.extraArgs[name].trackVarFiles(basedir)
	}

	child.sweep()
	for _, inc := range child.includes {
		facts.Includes = append(facts.Includes, inc.path)
		inc.scope.sweep()
	}

	facts.Reads = r.sortedReads()
	facts.Undetermined = r.undetermined
	sort.SliceStable(facts.Undetermined, func(i, j int) bool {
		a, b := facts.Undetermined[i].Range, facts.Undetermined[j].Range
		if a.Filename != b.Filename {
			return a.Filename < b.Filename
		}
		return a.Start.Byte < b.Start.Byte
	})
	return facts, nil
}

// run is the state of one Load.
type run struct {
	x *Extractor

	// original is the configuration being loaded.
	original string

	reads        map[string]struct{}
	undetermined []Undetermined

	// unknownReads counts the calls of reading functions that got a path
	// that is not known.
	unknownReads int

	// reasons collects why values became unknown during the evaluation in
	// progress.
	reasons *[]string

	readConfigs map[string]*readConfig
}

func (r *run) newScope(f *file, cfgPath string) *scope {
	return &scope{
		run:     r,
		file:    f,
		cfgPath: cfgPath,
		locals:  map[string]*local{},
	}
}

// read records that the configuration depends on the file or directory at
// path.
func (r *run) read(path string) {
	r.reads[filepath.Clean(path)] = struct{}{}
}

// reason records why a value became unknown.
func (r *run) reason(format string, args ...any) {
	if r.reasons != nil {
		*r.reasons = append(*r.reasons, fmt.Sprintf(format, args...))
	}
}

func (r *run) addUndetermined(rng hcl.Range, reasons []string) {
	for _, u := range r.undetermined {
		if u.Range == rng {
			return
		}
	}
	reason := strings.Join(unique(reasons), "; ")
	if reason == "" {
		reason = "the path is not known"
	}
	r.undetermined = append(r.undetermined, Undetermined{Range: rng, Reason: reason})
}

func (r *run) sortedReads() []string {
	reads := make([]string, 0, len(r.reads))
	for path := range r.reads {
		reads = append(reads, path)
	}
	sort.Strings(reads)
	return reads
}

// scope evaluates the expressions of one file.
type scope struct {
	run  *run
	file *file

	// cfgPath is the configuration that functions take as the current one.
	// For an included file this is the including configuration.
	cfgPath string

	// includedBy is set when the file is evaluated as the target of an
	// include block.
	includedBy *include

	// includes are the include blocks of the file.
	includes []*include

	// loadingIncludes is set while the include blocks are evaluated.
	loadingIncludes bool

	locals map[string]*local
	funcs  map[string]function.Function

	// The values of the variables include and feature, and of the
	// configuration as a whole. They are evaluated once, when needed.
	includeVal       *cty.Value
	includeReasons   []string
	featureVal       *cty.Value
	configVal        *cty.Value
	configReasons    []string
	evaluatingConfig bool
}

// local is the state of a local of a scope.
type local struct {
	evaluating bool
	val        cty.Value
	reasons    []string
}

// knownRoots are the variables that can be referred to in a configuration.
var knownRoots = map[string]struct{}{
	"local":      {},
	"include":    {},
	"dependency": {},
	"feature":    {},
	"values":     {},
	"unit":       {},
	"stack":      {},
}

// eval evaluates expr. If it cannot be evaluated, the value is unknown. The
// reasons tell why the value is not wholly known.
func (s *scope) eval(expr hclsyntax.Expression) (cty.Value, []string, hcl.Diagnostics) {
	var (
		reasons   []string
		allLocals bool
	)
	needLocals := map[string]struct{}{}
	vars := map[string]cty.Value{}

	for _, traversal := range expr.Variables() {
		switch root := traversal.RootName(); root {
		case "local":
			if name, ok := firstAttr(traversal); ok {
				needLocals[name] = struct{}{}
			} else {
				allLocals = true
			}
		case "include":
			val, rs := s.includeValue()
			vars[root] = val
			reasons = append(reasons, rs...)
		case "feature":
			vars[root] = s.featureValue()
		case "dependency":
			vars[root] = cty.DynamicVal
			reasons = append(reasons, "the outputs and inputs of a dependency are not known to Terramate")
		case "values", "unit", "stack":
			vars[root] = cty.DynamicVal
			reasons = append(reasons, "the values of Terragrunt Stacks are not known to Terramate")
		}
	}

	if allLocals {
		for name := range s.file.locals {
			needLocals[name] = struct{}{}
		}
	}
	localVals := map[string]cty.Value{}
	for name := range needLocals {
		l := s.local(name)
		if l == nil {
			continue
		}
		localVals[name] = l.val
		reasons = append(reasons, l.reasons...)
	}
	vars["local"] = cty.ObjectVal(localVals)

	var recorded []string
	outer := s.run.reasons
	s.run.reasons = &recorded
	val, diags := expr.Value(s.evalContext(vars))
	s.run.reasons = outer

	reasons = append(reasons, recorded...)
	if diags.HasErrors() {
		reasons = append(reasons, diagReason(diags))
		return cty.DynamicVal, unique(reasons), diags
	}
	if val.IsWhollyKnown() {
		return val, nil, nil
	}
	return val, unique(reasons), nil
}

// local evaluates the local with the given name, once. It returns nil if the
// file does not declare it.
func (s *scope) local(name string) *local {
	if l, ok := s.locals[name]; ok {
		if l.evaluating {
			return &local{
				val:     cty.DynamicVal,
				reasons: []string{"local." + name + " refers to itself"},
			}
		}
		return l
	}
	attr, ok := s.file.locals[name]
	if !ok {
		return nil
	}
	l := &local{evaluating: true}
	s.locals[name] = l
	l.val, l.reasons, _ = s.eval(attr.Expr)
	l.evaluating = false
	return l
}

// needValue evaluates the expression of attr, which a fact depends on. It
// fails if the value is not known.
func (s *scope) needValue(attr *hclsyntax.Attribute, what string) (cty.Value, error) {
	val, reasons, _ := s.eval(attr.Expr)
	if !val.IsWhollyKnown() {
		return cty.NilVal, errors.E(attr.Expr.Range(),
			"cannot determine %s: %s", what, strings.Join(reasons, "; "))
	}
	return val, nil
}

func (s *scope) needString(attr *hclsyntax.Attribute, what string) (string, error) {
	val, err := s.needValue(attr, what)
	if err != nil {
		return "", err
	}
	if val.IsNull() || val.Type() != cty.String {
		return "", errors.E(attr.Expr.Range(), "%s must be a string", what)
	}
	return val.AsString(), nil
}

func (s *scope) needStrings(attr *hclsyntax.Attribute, what string) ([]string, error) {
	val, err := s.needValue(attr, what)
	if err != nil {
		return nil, err
	}
	if val.IsNull() {
		return nil, nil
	}
	if !val.CanIterateElements() {
		return nil, errors.E(attr.Expr.Range(), "%s must be a list of strings", what)
	}
	var strs []string
	for it := val.ElementIterator(); it.Next(); {
		_, elem := it.Element()
		if elem.IsNull() || elem.Type() != cty.String {
			return nil, errors.E(attr.Expr.Range(), "%s must be a list of strings", what)
		}
		strs = append(strs, elem.AsString())
	}
	return strs, nil
}

// sweep records the paths of all calls to reading functions in the file,
// wherever they are.
func (s *scope) sweep() {
	sweptRoots := map[hclsyntax.Expression]struct{}{}
	for _, rc := range s.file.reads {
		switch {
		case rc.scoped:
			// The call cannot be evaluated on its own.
			if _, ok := sweptRoots[rc.root]; !ok {
				sweptRoots[rc.root] = struct{}{}
				s.sweepRoot(rc.root)
			}
		case isReadingFunc(rc.call.Name):
			s.sweepCall(rc.call)
		default:
			// A function that locates a file records the file that it
			// finds, so it is called.
			s.sweepRoot(rc.call)
		}
	}
}

// sweepCall records the path that the call of a reading function is given.
// The function is not called.
func (s *scope) sweepCall(call *hclsyntax.FunctionCallExpr) {
	numPathArgs := min(pathArgs(call.Name), len(call.Args))
	args := make([]cty.Value, numPathArgs)
	var reasons []string
	for i := range args {
		val, rs, _ := s.eval(call.Args[i])
		args[i] = val
		reasons = append(reasons, rs...)
	}
	if !s.record(call.Name, args) {
		s.run.addUndetermined(call.Range(), reasons)
	}
}

// sweepRoot evaluates an expression whose calls to reading functions cannot
// be evaluated on their own. The functions record the paths when they are
// called.
func (s *scope) sweepRoot(root hclsyntax.Expression) {
	before := s.run.unknownReads
	_, reasons, diags := s.eval(root)
	if s.run.unknownReads > before || (diags.HasErrors() && !failedInReadingFunction(diags)) {
		s.run.addUndetermined(root.Range(), reasons)
	}
}

// failedInReadingFunction tells if the evaluation failed inside of a reading
// function. Such a function records its path before it fails.
func failedInReadingFunction(diags hcl.Diagnostics) bool {
	for _, diag := range diags {
		if diag.Severity != hcl.DiagError {
			continue
		}
		extra, ok := hcl.DiagnosticExtra[hclsyntax.FunctionCallDiagExtra](diag)
		if !ok || !isReadingFunc(extra.CalledFunctionName()) {
			return false
		}
	}
	return true
}

// firstAttr returns the name of the attribute that the traversal takes from
// its root, as in local.name.
func firstAttr(traversal hcl.Traversal) (string, bool) {
	if len(traversal) < 2 {
		return "", false
	}
	switch step := traversal[1].(type) {
	case hcl.TraverseAttr:
		return step.Name, true
	case hcl.TraverseIndex:
		if step.Key.IsKnown() && !step.Key.IsNull() && step.Key.Type() == cty.String {
			return step.Key.AsString(), true
		}
	}
	return "", false
}

func diagReason(diags hcl.Diagnostics) string {
	for _, diag := range diags {
		if diag.Severity != hcl.DiagError {
			continue
		}
		if diag.Detail == "" {
			return diag.Summary
		}
		return diag.Summary + ": " + diag.Detail
	}
	return ""
}

func unique(strs []string) []string {
	if len(strs) < 2 {
		return strs
	}
	seen := map[string]struct{}{}
	var out []string
	for _, str := range strs {
		if _, ok := seen[str]; ok || str == "" {
			continue
		}
		seen[str] = struct{}{}
		out = append(out, str)
	}
	return out
}

// resolvePath returns path as a clean absolute host path. A relative path is
// taken as relative to basedir.
func resolvePath(basedir, path string) string {
	path = filepath.FromSlash(path)
	if !filepath.IsAbs(path) {
		path = filepath.Join(basedir, path)
	}
	return filepath.Clean(path)
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// defaultConfigPath returns the path of the configuration file of the
// directory dir.
func defaultConfigPath(dir string) string {
	var path string
	for _, name := range DefaultConfigNames {
		path = filepath.Join(dir, name)
		if fileExists(path) {
			break
		}
	}
	return path
}
