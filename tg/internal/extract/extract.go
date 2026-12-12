// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	// configuration, unless TG_SOURCE or TG_SOURCE_MAP redirect it. A local
	// source that they set is an absolute path. It is empty if the source
	// cannot be determined.
	Source string

	// UndeterminedSource tells where and why the source cannot be
	// determined, if it cannot. The configuration is a module all the
	// same, since it sets a source; the other facts are complete.
	UndeterminedSource *Undetermined

	// Dependencies are the directories of the enabled dependency blocks.
	Dependencies []string

	// DependenciesPaths are the directories listed in dependencies.paths.
	DependenciesPaths []string

	// Includes are the included configuration files, and the autoinclude
	// files that are merged into the configuration.
	Includes []string

	// Reads are the files and directories that the configuration reads,
	// locates or passes as var files. A path is listed whether or not it
	// exists.
	Reads []string

	// LoadReads are the ones of Reads that the values read that Terragrunt
	// evaluates to load the configuration, and the files that the
	// configurations among them include. Reads also has the ones of the
	// values that it evaluates to run the unit, like the inputs.
	LoadReads []string

	// Undetermined are the reads whose path could not be determined.
	Undetermined []Undetermined

	// Absent are the files that find_in_parent_folders looked for and did
	// not find, in the folders below the one where it found the file, and
	// the autoinclude files that would be merged into the configuration if
	// they existed. If one of them is added, it is found instead. If one
	// of them was deleted, it was found before.
	Absent []string

	// UnresolvedDependencies are the dependency blocks whose paths, or
	// whether they are enabled, could not be determined. Their
	// dependencies are missing from Dependencies; the other facts are
	// complete.
	UnresolvedDependencies []Undetermined

	// OtherDependencies are the directories of the enabled dependency
	// blocks that only other Terragrunt versions have, because they take
	// the feature flags differently. They do not order the module, so that
	// the dependencies of different versions form no cycle, but a change
	// in them changes the module.
	OtherDependencies []string

	// OtherUnresolvedDependencies are the dependency blocks that only
	// other Terragrunt versions have and whose paths, or whether they are
	// enabled, could not be determined. Their dependencies are missing from
	// OtherDependencies.
	OtherUnresolvedDependencies []Undetermined

	// UnresolvedDependenciesPaths are the dependencies blocks whose paths
	// could not be determined. Their paths are missing from
	// DependenciesPaths; the other facts are complete.
	UnresolvedDependenciesPaths []Undetermined

	// Env are the environment variables that the configuration looks up.
	// In another environment, the facts can differ.
	Env []string

	// RunsCommands tells if the configuration runs commands with run_cmd.
	// The environment variables that a command reads are not known, so
	// the facts can differ in any other environment.
	RunsCommands bool

	// Warnings are about constructs that Terramate accepts and some
	// Terragrunt versions reject.
	Warnings []Warning
}

// Warning is about a construct of a configuration that Terramate accepts
// and some Terragrunt versions reject.
type Warning struct {
	// Range is where the construct is in the configuration.
	Range hcl.Range

	// Message tells what is wrong and how to fix it.
	Message string
}

// ErrUndetermined is the kind of error of a value that a fact needs and
// that cannot be determined.
const ErrUndetermined errors.Kind = "the value cannot be determined"

// Env is the environment that Terragrunt runs with, where it differs from
// the environment of the process.
type Env struct {
	// Vars are environment variables that are set in addition to the ones
	// of the process, or instead of them.
	Vars map[string]string

	// Features are the feature flags that the command line sets, as
	// KEY=VALUE. If there are any, Terragrunt 0.88.0 and later take no
	// feature flags from the environment. Terragrunt 0.82.0 takes both,
	// and the command line wins.
	Features []string

	// CommandLine is the command line of Terragrunt, if it is known. If it
	// is nil, the command and its arguments are not known, as they are only
	// known when Terragrunt runs, and the --source flag is the one that the
	// environment sets.
	CommandLine *CommandLine
}

// CommandLine is the command line of Terragrunt, as the functions
// get_terraform_command, get_terraform_cli_args and
// get_terragrunt_source_cli_flag return it.
type CommandLine struct {
	// Command is the command that Terragrunt runs, e.g. plan.
	Command string

	// Args are the arguments of the command.
	Args []string

	// SourceFlag is the value of the --source flag.
	SourceFlag string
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
	aws       awsCache
}

// New returns a new Extractor.
func New() *Extractor {
	return &Extractor{}
}

// Load reads the configuration file at the absolute path cfgfile, in the
// environment of the process.
func (x *Extractor) Load(cfgfile string) (*Facts, error) {
	return x.LoadWithEnv(cfgfile, Env{})
}

// LoadWithEnv reads the configuration file at the absolute path cfgfile, in
// the environment that env changes.
//
// Terragrunt 1.1.0 and later merge autoinclude files, which older versions
// ignore. If the configuration has one, it is evaluated both ways.
//
// If the command line sets feature flags, Terragrunt 0.88.0 and later ignore
// the ones of the environment, and Terragrunt 0.82.0 merges them. If the
// configuration evaluates feature flags and the environment sets some, the
// configuration is evaluated as Terragrunt 0.82.0 does too.
//
// Terragrunt 0.91.3 and earlier evaluate the variable feature of the files
// that the configuration includes or reads with the feature flags of the
// configuration over their own, later versions with their own. The flags of
// the configuration include the ones of the files that it merges. If such a
// file evaluates it and the configuration has feature flags, the
// configuration is evaluated both ways.
//
// get_default_retryable_errors returns other errors in Terragrunt before
// 0.99.0, in 0.99.0 to 1.0.0, and in later versions. If the configuration
// calls it, it is evaluated with the errors of each.
//
// The facts are then what either version needs: see combineFacts.
func (x *Extractor) LoadWithEnv(cfgfile string, env Env) (*Facts, error) {
	cfgfile = filepath.Clean(cfgfile)
	facts, r, err := x.load(cfgfile, env, loadOptions{})
	if r == nil {
		return facts, err
	}
	runs := []*run{r}
	envFeaturesIgnored := r.envFeaturesIgnored
	if r.autoincluded {
		older, olderRun, olderErr := x.load(cfgfile, env, loadOptions{ignoreAutoinclude: true})
		runs = append(runs, olderRun)
		envFeaturesIgnored = envFeaturesIgnored || (olderRun != nil && olderRun.envFeaturesIgnored)
		facts, err = combineFacts(cfgfile, autoincludeSplit, facts, err, older, olderErr)
	}
	unitFeatures := false
	for _, r := range runs {
		unitFeatures = unitFeatures || (r != nil && r.usesUnitFeatures())
	}
	if unitFeatures {
		// These versions ignore the autoinclude files too, and return the
		// retryable errors of Terragrunt before 0.99.0.
		older, olderRuns, olderErr := x.loadWithUnitFeatures(cfgfile, env, loadOptions{
			unitFeatures:      true,
			ignoreAutoinclude: true,
			retryableErrors:   retryableErrors082,
		})
		runs = append(runs, olderRuns...)
		olderRun := olderRuns[len(olderRuns)-1]
		envFeaturesIgnored = envFeaturesIgnored || (olderRun != nil && olderRun.envFeaturesIgnored)
		facts, err = combineFacts(cfgfile, unitFeaturesSplit, facts, err, older, olderErr)
	}
	if envFeaturesIgnored {
		// Terragrunt 0.82.0 ignores the autoinclude files too.
		merged, mergedRuns, mergedErr := x.loadWithUnitFeatures(cfgfile, env, loadOptions{
			mergeEnvFeatures:  true,
			unitFeatures:      unitFeatures,
			ignoreAutoinclude: true,
			retryableErrors:   retryableErrors082,
		})
		runs = append(runs, mergedRuns...)
		facts, err = combineFacts(cfgfile, featureSplit, facts, err, merged, mergedErr)
	}
	if usesRetryableErrors(runs) {
		// The versions that return other errors ignore the autoinclude
		// files too.
		for _, older := range retryableErrorsSplits {
			olderFacts, olderRun, olderErr := x.load(cfgfile, env, loadOptions{
				ignoreAutoinclude: true,
				retryableErrors:   older.errors,
			})
			runs = append(runs, olderRun)
			facts, err = combineFacts(cfgfile, older.split, facts, err, olderFacts, olderErr)
		}
	}
	return withLookups(facts, runs), err
}

// loadWithUnitFeatures loads the configuration as Terragrunt 0.91.3 and
// earlier do if opts evaluate the other files with the feature flags of the
// unit. These versions take the flags of the unit from a first parse of it,
// in which the files evaluate the variable feature with their own flags and
// the flags of the same environment and command line. A file that an include
// block of the unit evaluates has the flags of the includes of that parse,
// also of the ones that follow, so the configuration is first parsed if such
// a file evaluates the variable feature. It returns the runs of the loads,
// the one of the facts last.
func (x *Extractor) loadWithUnitFeatures(cfgfile string, env Env, opts loadOptions) (*Facts, []*run, error) {
	facts, r, err := x.load(cfgfile, env, opts)
	if !opts.unitFeatures || r == nil || !r.featureBeforeUnitIncludes {
		return facts, []*run{r}, err
	}
	_, firstRun, _ := x.load(cfgfile, env, loadOptions{
		mergeEnvFeatures:  opts.mergeEnvFeatures,
		ignoreAutoinclude: opts.ignoreAutoinclude,
		retryableErrors:   opts.retryableErrors,
	})
	if firstRun == nil {
		return facts, []*run{r}, err
	}
	opts.firstParseIncludes = firstRun.unit.mergedIncludes()
	facts, r, err = x.load(cfgfile, env, opts)
	return facts, []*run{firstRun, r}, err
}

// usesUnitFeatures tells if Terragrunt 0.91.3 and earlier evaluate a file
// of the run with the feature flags of the unit: the file evaluates the
// variable feature, and the unit has feature flags, its own or the ones of a
// file that it merges.
func (r *run) usesUnitFeatures() bool {
	return r.othersUseUnitFeatures || (r.featureBeforeUnitIncludes && r.unit.hasFeatures())
}

// usesRetryableErrors tells if one of the runs called
// get_default_retryable_errors.
func usesRetryableErrors(runs []*run) bool {
	for _, r := range runs {
		if r != nil && r.usesRetryableErrors {
			return true
		}
	}
	return false
}

// withLookups returns the facts of a module with the environment variables
// that any of the runs looked up, and with the commands that any of them
// ran. A version that fails on the configuration, or for which it is no
// module, can load it in another environment, with other facts.
func withLookups(facts *Facts, runs []*run) *Facts {
	if facts == nil || !facts.IsModule || len(runs) < 2 {
		return facts
	}
	combined := *facts
	for _, r := range runs {
		if r == nil {
			continue
		}
		combined.Env = unionPaths(combined.Env, sortedKeys(r.envLookups))
		combined.RunsCommands = combined.RunsCommands || r.runsCommands
	}
	return &combined
}

// loadOptions tell how a configuration is loaded, as which Terragrunt
// versions load it.
type loadOptions struct {
	// mergeEnvFeatures merges the feature flags of the command line into
	// the ones of the environment, as Terragrunt 0.82.0 does.
	mergeEnvFeatures bool

	// ignoreAutoinclude ignores the autoinclude files, as Terragrunt
	// before 1.1.0 does.
	ignoreAutoinclude bool

	// unitFeatures evaluates the variable feature of the files other than
	// the configuration with the feature flags of the configuration over
	// their own, as Terragrunt 0.91.3 and earlier do.
	unitFeatures bool

	// firstParseIncludes are the includes that the configuration merges
	// in the first parse of these versions, whose feature flags they
	// take as the ones of the configuration. If nil, they are the ones
	// that the configuration merges.
	firstParseIncludes []include

	// retryableErrors are the errors that get_default_retryable_errors
	// returns. If nil, they are the ones of the latest versions.
	retryableErrors []string
}

// load reads the configuration file at cfgfile, as opts tell. The run is
// nil if the file cannot be parsed.
func (x *Extractor) load(cfgfile string, env Env, opts loadOptions) (*Facts, *run, error) {
	f, err := x.parse(cfgfile)
	if err != nil {
		return nil, nil, err
	}

	r := &run{
		mergeEnvFeatures:   opts.mergeEnvFeatures,
		unitFeatures:       opts.unitFeatures,
		firstParseIncludes: opts.firstParseIncludes,
		ignoreAutoinclude:  opts.ignoreAutoinclude,
		retryableErrors:    opts.retryableErrors,
		x:                  x,
		original:           cfgfile,
		reads:              map[string]struct{}{},
		absent:             map[string]struct{}{},
		readConfigs:        map[string]*readConfig{},
		env:                env,
		envLookups:         map[string]struct{}{},
		cmdResults:         map[string]cmdResult{},
		awsResults:         map[string]awsResult{},
	}
	child := r.newScope(f, cfgfile)
	r.unit = child
	if err := child.loadIncludes(); err != nil {
		return nil, r, err
	}
	if err := child.loadAutoinclude(); err != nil {
		return nil, r, err
	}
	if err := child.checkFeatureDefaults(); err != nil {
		return nil, r, err
	}

	merged := child.mergedConfig()
	// A source that cannot be determined is set, as far as Terramate
	// knows, so the configuration is a module whose source is not known.
	// A source on which Terragrunt fails is an error, as it is for
	// Terragrunt.
	var undeterminedSource *Undetermined
	source, isModule, failed, err := merged.resolveSource()
	if errors.IsKind(err, ErrUndetermined) && !failed {
		u := undeterminedOf(err)
		undeterminedSource, isModule, err = &u, true, nil
	}
	if err != nil {
		return nil, r, err
	}
	if !isModule {
		r.sweeping = true
		if err := child.checkValues(); err != nil {
			return nil, r, err
		}
		return &Facts{}, r, nil
	}
	if err := merged.checkNullConfigPaths(); err != nil {
		return nil, r, err
	}
	facts := &Facts{IsModule: true, UndeterminedSource: undeterminedSource}

	// A dependency that cannot be determined only leaves the dependencies
	// incomplete. The caller decides if it needs them.
	unresolved := func(list *[]Undetermined, err error) bool {
		if !errors.IsKind(err, ErrUndetermined) {
			return false
		}
		*list = append(*list, undeterminedOf(err))
		return true
	}

	basedir := filepath.Dir(cfgfile)
	if undeterminedSource == nil {
		facts.Source = r.redirectSource(source, basedir, merged)
	} else if redirected, ok := r.sourceFlag(); ok {
		// The module is in the source of the flag, whatever the source of
		// the configuration is.
		facts.Source, facts.UndeterminedSource = redirectedPath(basedir, redirected), nil
	}
	for _, name := range merged.dependencyNames {
		dep := merged.dependency[name]
		dir, enabled, warn, err := dep.resolve(name, basedir)
		if warn != nil {
			facts.Warnings = append(facts.Warnings, *warn)
		}
		if err != nil {
			if unresolved(&facts.UnresolvedDependencies, err) {
				continue
			}
			return nil, r, err
		}
		if enabled {
			facts.Dependencies = append(facts.Dependencies, dir)
		}
	}
	for _, paths := range merged.dependenciesPaths {
		dirs, err := paths.scope.needStrings(paths.attr, "dependencies.paths")
		if err != nil {
			if unresolved(&facts.UnresolvedDependenciesPaths, err) {
				continue
			}
			return nil, r, err
		}
		for _, dir := range dirs {
			facts.DependenciesPaths = append(facts.DependenciesPaths, resolvePath(basedir, dir))
		}
	}

	for _, name := range merged.extraArgNames {
		merged.extraArgs[name].trackVarFiles(basedir)
	}

	// The facts are complete. What the sweep evaluates is only used to find
	// the files that are read, so it runs no commands.
	r.sweeping = true
	if err := child.checkValues(); err != nil {
		return nil, r, err
	}
	facts.LoadReads = r.loadReads()
	facts.Includes = child.sweepConfig()
	// A sweep can read more configurations, which are swept in turn.
	for i := 0; i < len(r.readConfigsToSweep); i++ {
		r.readConfigsToSweep[i].sweep()
	}

	facts.Reads = r.sortedReads()
	facts.Absent = r.sortedAbsent()
	facts.Env = sortedKeys(r.envLookups)
	facts.RunsCommands = r.runsCommands
	facts.Undetermined = r.undetermined
	sortUndetermined(facts.Undetermined)
	return facts, r, nil
}

// sortUndetermined sorts the reads by their place in the configuration.
func sortUndetermined(reads []Undetermined) {
	sort.SliceStable(reads, func(i, j int) bool {
		a, b := reads[i].Range, reads[j].Range
		if a.Filename != b.Filename {
			return a.Filename < b.Filename
		}
		return a.Start.Byte < b.Start.Byte
	})
}

// run is the state of one Load.
type run struct {
	x *Extractor

	// original is the configuration being loaded.
	original string

	reads        map[string]struct{}
	undetermined []Undetermined

	// absent are the files that find_in_parent_folders looked for and did
	// not find.
	absent map[string]struct{}

	// unknownReads counts the calls of reading functions that got a path
	// that is not known.
	unknownReads int

	// reasons collects why values became unknown during the evaluation in
	// progress.
	reasons *[]string

	readConfigs map[string]*readConfig

	// readConfigsToSweep are the configurations that are read, in the
	// order that they are first read. They are swept after the facts.
	readConfigsToSweep []*readConfig

	// sweeping is set once the facts are complete and the reads of the
	// configuration are swept.
	sweeping bool

	// sweepCommands is set while the sweep determines a read whose path
	// needs the output of a command, which the sweep then runs, or the AWS
	// identity, which the sweep then asks AWS for.
	sweepCommands bool

	// skippedCommands counts the evaluations whose value depends on a
	// command that the sweep did not run, or on a call to AWS that it did
	// not make.
	skippedCommands int

	// rootCmdResults are the results of the commands without cache that
	// the sweep ran to evaluate an expression, by their cache key.
	rootCmdResults map[string]cmdResult

	// replayCommands is set while the sweep evaluates the loops of an
	// expression again, to tell if they skipped reads. A command without
	// cache then gives the result of rootCmdResults, and does not run
	// again: Terragrunt ran it once for the expression.
	replayCommands bool

	// cmdResults are the results of the commands that run_cmd ran for the
	// facts with cache, by their cache key.
	cmdResults map[string]cmdResult

	// awsResults are the results of the calls to AWS that the facts made,
	// by the call.
	awsResults map[string]awsResult

	// scopeFiles are the files that are evaluated for a configuration, by
	// its path: the configuration and the files that it includes.
	scopeFiles map[string][]*file

	// env is the environment that Terragrunt runs with.
	env Env

	// envLookups are the environment variables that were looked up.
	envLookups map[string]struct{}

	// runsCommands tells if a command ran for the facts.
	runsCommands bool

	// mergeEnvFeatures tells to merge the feature flags of the command
	// line into the ones of the environment, as Terragrunt 0.82.0 does.
	mergeEnvFeatures bool

	// envFeaturesIgnored is set if the configuration evaluates feature
	// flags, the command line sets some, and the environment sets some
	// too, which only Terragrunt 0.82.0 takes.
	envFeaturesIgnored bool

	// ignoreAutoinclude tells to ignore the autoinclude files, as
	// Terragrunt before 1.1.0 does.
	ignoreAutoinclude bool

	// unit evaluates the configuration being loaded.
	unit *scope

	// unitFeatures tells to evaluate the variable feature of the other
	// files with the feature flags of the unit over their own, as
	// loadOptions has it.
	unitFeatures bool

	// firstParseIncludes are the includes whose feature flags the unit has
	// for the other files, as loadOptions has them, and firstParseScopes
	// evaluate them.
	firstParseIncludes []include
	firstParseScopes   []*scope

	// othersUseUnitFeatures is set if a file that the configuration
	// includes or reads evaluates the variable feature, and the
	// configuration has feature flags, its own or the ones of a file that
	// it merges, which Terragrunt 0.91.3 and earlier take for that file.
	othersUseUnitFeatures bool

	// featureBeforeUnitIncludes is set if a file evaluates the variable
	// feature while the include blocks of the unit are evaluated, when
	// the feature flags that the unit merges are not all known.
	featureBeforeUnitIncludes bool

	// autoincluded is set if an autoinclude file is merged into a
	// configuration of the run.
	autoincluded bool

	// retryableErrors are the errors that get_default_retryable_errors
	// returns, as loadOptions has them.
	retryableErrors []string

	// usesRetryableErrors is set if get_default_retryable_errors is called.
	usesRetryableErrors bool
}

// cmdResult is the result of a command that run_cmd ran.
type cmdResult struct {
	out string
	err error
}

// lookupEnv returns the environment variable that Terragrunt sees, and
// records that it is looked up.
func (r *run) lookupEnv(name string) (string, bool) {
	r.envLookups[name] = struct{}{}
	if val, ok := lookupVar(r.env.Vars, name, runtime.GOOS == "windows"); ok {
		return val, true
	}
	return os.LookupEnv(name)
}

// lookupVar returns the variable of vars named name. With fold, names are
// compared case-insensitively, as on Windows. Of the variables whose names
// differ only by case, the last in the order of their names is the one that
// a command sees: they are appended to its environment in that order.
func lookupVar(vars map[string]string, name string, fold bool) (string, bool) {
	if !fold {
		val, ok := vars[name]
		return val, ok
	}
	match, found := "", false
	for key := range vars {
		if strings.EqualFold(key, name) && (!found || key > match) {
			match, found = key, true
		}
	}
	if !found {
		return "", false
	}
	return vars[match], true
}

// sortedKeys returns the keys of the set in order.
func sortedKeys(set map[string]struct{}) []string {
	var keys []string
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (r *run) newScope(f *file, cfgPath string) *scope {
	if r.scopeFiles == nil {
		r.scopeFiles = map[string][]*file{}
	}
	r.scopeFiles[cfgPath] = append(r.scopeFiles[cfgPath], f)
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

// undeterminedOf returns where and why a value cannot be determined, as the
// error of kind ErrUndetermined tells.
func undeterminedOf(err error) Undetermined {
	u := Undetermined{Reason: err.Error()}
	if e, ok := err.(*errors.Error); ok {
		u.Range, u.Reason = e.FileRange, e.Description
	}
	return u
}

// failure returns the error of a value on which Terragrunt fails, which
// needValueFailing gives as an error of kind ErrUndetermined, as an error
// of no kind. Such a value fails the load, also where the fact that needs
// it is not needed.
func failure(err error) error {
	u := undeterminedOf(err)
	return errors.E(u.Range, "%s", u.Reason)
}

// addUndeterminedErr records that the reads cannot be determined where and
// why the error of kind ErrUndetermined tells.
func (r *run) addUndeterminedErr(err error) {
	u := undeterminedOf(err)
	r.addUndetermined(u.Range, []string{u.Reason})
}

// stale tells if a value that is kept, whose value is not known for the
// given reasons, must be evaluated again: it depends on a command or a call
// to AWS that the sweep skipped, and the sweep now runs commands.
func (r *run) stale(reasons []string) bool {
	return r.sweepCommands && skippedCall(reasons)
}

// skippedCall tells if a value is not known for the given reasons because
// the sweep did not run a command or call AWS for it.
func skippedCall(reasons []string) bool {
	return slices.Contains(reasons, reasonNoCommand) || slices.Contains(reasons, reasonNoAWSCall)
}

// sweepRead records the paths of a read at rng with determine, which tells
// if it determined them, and why not. The sweep runs no commands, but if a
// path needs the output of one, determine runs again with the commands run,
// as Terragrunt runs them. If the paths are still not known, the read is
// undetermined.
func (r *run) sweepRead(rng hcl.Range, determine func() (bool, []string)) {
	skipped := r.skippedCommands
	ok, reasons := determine()
	if !ok && !r.sweepCommands && r.skippedCommands > skipped {
		r.sweepCommands = true
		ok, reasons = determine()
		r.sweepCommands = false
	}
	if !ok {
		r.addUndetermined(rng, reasons)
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

// sortedAbsent returns the files that were looked for and not found, and
// that are not read.
func (r *run) sortedAbsent() []string {
	absent := make([]string, 0, len(r.absent))
	for path := range r.absent {
		if _, ok := r.reads[path]; !ok {
			absent = append(absent, path)
		}
	}
	sort.Strings(absent)
	return absent
}

// loadReads returns the files that are read so far, and the ones that the
// configurations among them include, which are only recorded as reads once the
// configurations are swept.
func (r *run) loadReads() []string {
	reads := r.sortedReads()
	for _, read := range r.readConfigsToSweep {
		if read.scope == nil {
			continue
		}
		for _, inc := range read.scope.includes {
			reads = append(reads, inc.path)
		}
	}
	slices.Sort(reads)
	return slices.Compact(reads)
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

	// notLoaded are the files that the scope includes or autoincludes and
	// that failed to load, which only a configuration that fails to load
	// has.
	notLoaded []string

	// autoinclude evaluates the autoinclude file that is merged into the
	// file, if there is one.
	autoinclude *scope

	// isAutoinclude is set if the file is an autoinclude file. The files
	// that it includes get no autoinclude.
	isAutoinclude bool

	locals map[string]*local
	funcs  map[string]function.Function

	// The values of the variable feature, of the configuration as a whole
	// and of its attributes and blocks. They are evaluated once, when needed.
	featureVal        *cty.Value
	featureReasons    []string
	featureFailed     bool
	evaluatingFeature bool
	configVal         *cty.Value
	configReasons     []string
	configFailed      bool
	evaluatingConfig  bool
	topVals           map[string]*topValue
}

// topValue is the value of the attribute or of the blocks of a
// configuration with one name.
type topValue struct {
	val     cty.Value
	isSet   bool
	reasons []string
	// failed tells that the evaluation failed, as evalFailing does.
	failed bool
}

// local is the state of a local of a scope.
type local struct {
	evaluating bool
	val        cty.Value
	reasons    []string
	// failed tells that the evaluation failed, as it fails in Terragrunt.
	failed bool
}

// reasonDependency is why the values of a dependency block are not known.
const reasonDependency = "the outputs and inputs of a dependency are not known to Terramate"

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

// notTemplates returns the errors of the strings in expr that are not
// templates.
func (s *scope) notTemplates(expr hclsyntax.Expression) hcl.Diagnostics {
	if len(s.file.notTemplates) == 0 {
		return nil
	}
	var diags hcl.Diagnostics
	_ = hclsyntax.VisitAll(expr, func(node hclsyntax.Node) hcl.Diagnostics {
		if expr, ok := node.(hclsyntax.Expression); ok {
			diags = append(diags, s.file.notTemplates[expr]...)
		}
		return nil
	})
	return diags
}

// eval evaluates expr. If it cannot be evaluated, the value is unknown. The
// reasons tell why the value is not wholly known.
func (s *scope) eval(expr hclsyntax.Expression) (cty.Value, []string, hcl.Diagnostics) {
	val, reasons, diags, _ := s.evalFailing(expr)
	return val, reasons, diags
}

// evalFailing does what eval does, and tells if the evaluation failed, as
// Terragrunt fails on it, and not only depends on values that Terramate
// does not know: the expression, or a local, a part of an exposed include
// or a feature flag that it refers to, fails.
func (s *scope) evalFailing(expr hclsyntax.Expression) (cty.Value, []string, hcl.Diagnostics, bool) {
	if diags := s.notTemplates(expr); diags.HasErrors() {
		return cty.DynamicVal, []string{diagReason(diags)}, diags, true
	}

	vars, reasons, failed := s.exprVars(expr)

	var recorded []string
	outer := s.run.reasons
	s.run.reasons = &recorded
	val, diags := expr.Value(s.evalContext(vars))
	s.run.reasons = outer

	reasons = append(reasons, recorded...)
	if skippedCall(reasons) {
		s.run.skippedCommands++
	}
	if diags.HasErrors() {
		reasons = append(reasons, diagReason(diags))
		return cty.DynamicVal, unique(reasons), diags, true
	}
	if val.IsWhollyKnown() {
		return val, nil, nil, false
	}
	return val, unique(reasons), nil, failed
}

// exprVars returns the variables that expr refers to, and why they are not
// wholly known. It tells if one of them failed, as evalFailing does.
func (s *scope) exprVars(expr hclsyntax.Expression) (map[string]cty.Value, []string, bool) {
	var (
		reasons   []string
		allLocals bool
		failed    bool
	)
	needLocals := map[string]struct{}{}
	vars := map[string]cty.Value{}
	var includeRefs []hcl.Traversal

	for _, traversal := range expr.Variables() {
		switch root := traversal.RootName(); root {
		case "local":
			if name, ok := firstAttr(traversal); ok {
				needLocals[name] = struct{}{}
			} else {
				allLocals = true
			}
		case "include":
			includeRefs = append(includeRefs, traversal)
		case "feature":
			val, rs := s.featureValue()
			vars[root] = val
			reasons = append(reasons, rs...)
			failed = failed || s.featureFailed
		case "dependency":
			vars[root] = cty.DynamicVal
			reasons = append(reasons, reasonDependency)
		case "values", "unit", "stack":
			vars[root] = cty.DynamicVal
			reasons = append(reasons, "the values of Terragrunt Stacks are not known to Terramate")
		}
	}

	if len(includeRefs) > 0 {
		val, rs, incFailed := s.includeValue(includeRefs)
		vars["include"] = val
		reasons = append(reasons, rs...)
		failed = failed || incFailed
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
		failed = failed || l.failed
	}
	vars["local"] = cty.ObjectVal(localVals)
	return vars, reasons, failed

}

// local evaluates the local with the given name, once. It returns nil if the
// file does not declare it.
func (s *scope) local(name string) *local {
	if l, ok := s.locals[name]; ok {
		if l.evaluating {
			return &local{
				val:     cty.DynamicVal,
				reasons: []string{"local." + name + " refers to itself"},
				failed:  true,
			}
		}
		if !s.run.stale(l.reasons) {
			return l
		}
	}
	attr, ok := s.file.locals[name]
	if !ok {
		return nil
	}
	l := &local{evaluating: true}
	s.locals[name] = l
	l.val, l.reasons, _, l.failed = s.evalFailing(attr.Expr)
	l.evaluating = false
	return l
}

// needValueFailing evaluates the expression of attr, which a fact depends
// on. It fails if the value is not known, and tells if the evaluation
// failed, as evalFailing does. The value has no marks, like the one of
// sensitive.
func (s *scope) needValueFailing(attr *hclsyntax.Attribute, what string) (cty.Value, bool, error) {
	val, reasons, _, failed := s.evalFailing(attr.Expr)
	if !val.IsWhollyKnown() {
		reason := strings.Join(reasons, "; ")
		if reason == "" {
			reason = "the value is not known"
		}
		return cty.NilVal, failed, errors.E(ErrUndetermined, attr.Expr.Range(), "cannot determine %s: %s", what, reason)
	}
	val, _ = val.UnmarkDeep()
	return val, false, nil
}

func (s *scope) needString(attr *hclsyntax.Attribute, what string) (string, error) {
	str, isSet, err := s.needOptionalString(attr, what)
	if err != nil {
		return "", err
	}
	if !isSet {
		return "", errors.E(attr.Expr.Range(), "%s must be a string", what)
	}
	return str, nil
}

// needOptionalString does what needString does for an attribute that may be
// null, which is the same as not setting it. It tells if the attribute is
// set.
func (s *scope) needOptionalString(attr *hclsyntax.Attribute, what string) (string, bool, error) {
	str, isSet, _, err := s.needOptionalStringFailing(attr, what)
	return str, isSet, err
}

// needOptionalStringFailing does what needOptionalString does, and tells if
// the evaluation failed, as evalFailing does.
func (s *scope) needOptionalStringFailing(attr *hclsyntax.Attribute, what string) (string, bool, bool, error) {
	val, failed, err := s.needValueFailing(attr, what)
	if err != nil {
		return "", false, failed, err
	}
	if val.IsNull() {
		return "", false, false, nil
	}
	if val.Type() != cty.String {
		return "", false, false, errors.E(attr.Expr.Range(), "%s must be a string", what)
	}
	return val.AsString(), true, false, nil
}

// needStrings evaluates the expression of attr, which a fact depends on, as
// a list of strings. A value on which Terragrunt fails is an error that is
// not of kind ErrUndetermined.
func (s *scope) needStrings(attr *hclsyntax.Attribute, what string) ([]string, error) {
	val, failed, err := s.needValueFailing(attr, what)
	if failed {
		return nil, failure(err)
	}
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
		if !rc.scoped && s.notEvaluated(rc.tries) {
			// Terragrunt does not call the function.
			continue
		}
		switch {
		case rc.scoped:
			// The call cannot be evaluated on its own.
			if _, ok := sweptRoots[rc.root]; !ok {
				sweptRoots[rc.root] = struct{}{}
				s.sweepScoped(rc.root)
			}
		case rc.call.ExpandFinal:
			s.sweepExpandedCall(rc.call)
		case rendersTemplate(rc.call.Name):
			// The template is rendered, so that the files that it reads
			// are recorded too.
			s.sweepRoot(rc.call)
		case isReadingFunc(rc.call.Name):
			s.sweepCall(rc)
		default:
			// A function that locates a file records the file that it
			// finds, so it is called.
			s.sweepRoot(rc.call)
		}
	}
}

// sweepCall records the path that the call of a reading function is given.
// The function is not called.
func (s *scope) sweepCall(rc readCall) {
	call := rc.call
	s.run.sweepRead(call.Range(), func() (bool, []string) {
		numPathArgs := min(pathArgs(call.Name), len(call.Args))
		args := make([]cty.Value, numPathArgs)
		var reasons []string
		for i := range args {
			val, rs, diags := s.eval(call.Args[i])
			if diags.HasErrors() && failedInTrackedFunction(diags) && caught(rc.tries) {
				// The path is no file, as find_in_parent_folders found
				// none. Terragrunt does not call the function then, and
				// try or can catch the error.
				return true, nil
			}
			args[i] = val
			reasons = append(reasons, rs...)
		}
		return s.record(call.Name, args), reasons
	})
}

// notEvaluated tells if Terragrunt does not evaluate the argument of a call
// of try that holds a call: an argument before it succeeds with a value that
// is known. If Terramate cannot tell, the argument may be evaluated. An
// argument that refers to a variable of a for expression around the call of
// try cannot be evaluated on its own, even if the variable is named like a
// variable of the configuration.
func (s *scope) notEvaluated(tries []tryArg) bool {
	for _, t := range tries {
		if strings.TrimPrefix(t.call.Name, corePrefix) != funcTry {
			continue
		}
		for _, arg := range t.call.Args[:t.arg] {
			if isScoped(arg, t.call, t.fors) {
				continue
			}
			val, _, diags := s.eval(arg)
			if !diags.HasErrors() && val.IsWhollyKnown() {
				return true
			}
		}
	}
	return false
}

// caught tells if a call of try or can catches the error of a call that is
// in the given arguments of them. try does not catch the error of its last
// argument.
func caught(tries []tryArg) bool {
	for _, t := range tries {
		if strings.TrimPrefix(t.call.Name, corePrefix) == funcCan || t.arg < len(t.call.Args)-1 {
			return true
		}
	}
	return false
}

// sweepExpandedCall records the path of a call whose last argument is
// expanded into the arguments of the function. The function is only called
// if that argument is known.
func (s *scope) sweepExpandedCall(call *hclsyntax.FunctionCallExpr) {
	s.run.sweepRead(call.Range(), func() (bool, []string) {
		val, reasons, _ := s.eval(call.Args[len(call.Args)-1])
		if !val.IsKnown() {
			return false, reasons
		}
		return s.evalRoot(call)
	})
}

// sweepRoot evaluates an expression whose calls to reading functions cannot
// be evaluated on their own. The functions record the paths when they are
// called.
func (s *scope) sweepRoot(root hclsyntax.Expression) {
	s.run.sweepRead(root.Range(), func() (bool, []string) {
		return s.evalRoot(root)
	})
}

// sweepScoped evaluates the expression root, which holds calls to reading
// functions that cannot be evaluated on their own, as sweepRoot does. If
// the paths need the output of commands, only the slice of root that the
// calls depend on is evaluated again with the commands run, so that the
// commands in the other parts of root do not run.
func (s *scope) sweepScoped(root hclsyntax.Expression) {
	var slice hclsyntax.Expression
	s.run.sweepRead(root.Range(), func() (bool, []string) {
		if !s.run.sweepCommands {
			return s.evalRoot(root)
		}
		if slice == nil {
			var calls []*hclsyntax.FunctionCallExpr
			for _, rc := range s.file.reads {
				if rc.scoped && rc.root == root {
					calls = append(calls, rc.call)
				}
			}
			slice = readSlice(root, calls)
		}
		return s.evalRoot(slice)
	})
}

// evalRoot evaluates root as sweepRoot does, and tells if the paths of its
// calls to reading functions are determined, and why not.
func (s *scope) evalRoot(root hclsyntax.Expression) (bool, []string) {
	before := s.run.unknownReads
	outer := s.run.rootCmdResults
	s.run.rootCmdResults = map[string]cmdResult{}
	defer func() { s.run.rootCmdResults = outer }()
	val, reasons, diags := s.eval(root)
	switch {
	case s.run.unknownReads > before:
	case diags.HasErrors() && !failedInTrackedFunction(diags):
	case s.skippedCalls(root, val):
	default:
		return true, nil
	}
	return false, reasons
}

// skippedCalls tells if the for expression root, or a for expression in it,
// skipped the calls of reading functions in it for an element, given the
// value of root. A for expression does not evaluate its result for a
// collection, a condition or a key that is not known, so a part of the
// value is not known then.
func (s *scope) skippedCalls(root hclsyntax.Expression, val cty.Value) bool {
	if _, isFor := root.(*hclsyntax.ForExpr); !isFor || val.IsWhollyKnown() {
		return false
	}
	vars, _, _ := s.exprVars(root)
	outer, replay := s.run.reasons, s.run.replayCommands
	s.run.reasons, s.run.replayCommands = nil, true
	defer func() { s.run.reasons, s.run.replayCommands = outer, replay }()
	return skipsLoopReads(root, s.evalContext(vars))
}

// failedInTrackedFunction tells if the evaluation failed inside of a
// function that reads or locates a file. A function that reads a file
// records its path before it fails, and a function that locates a file
// fails if there is no such file.
func failedInTrackedFunction(diags hcl.Diagnostics) bool {
	for _, diag := range diags {
		if diag.Severity != hcl.DiagError {
			continue
		}
		extra, ok := hcl.DiagnosticExtra[hclsyntax.FunctionCallDiagExtra](diag)
		if !ok || !isTrackedFunc(extra.CalledFunctionName()) {
			return false
		}
	}
	return true
}

// firstAttr returns the name of the attribute that the traversal takes from
// its root, as in local.name.
func firstAttr(traversal hcl.Traversal) (string, bool) {
	attrs := attrPath(traversal)
	if len(attrs) == 0 {
		return "", false
	}
	return attrs[0], true
}

// attrPath returns the names of the attributes that the traversal takes
// from its root, one after the other, as far as they are names.
func attrPath(traversal hcl.Traversal) []string {
	var attrs []string
	for _, step := range traversal[1:] {
		switch step := step.(type) {
		case hcl.TraverseAttr:
			attrs = append(attrs, step.Name)
			continue
		case hcl.TraverseIndex:
			if step.Key.IsKnown() && !step.Key.IsNull() && step.Key.Type() == cty.String {
				attrs = append(attrs, step.Key.AsString())
				continue
			}
		}
		break
	}
	return attrs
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
// directory dir. It is the last name that is looked for if the directory
// has no configuration file, as in Terragrunt.
func defaultConfigPath(dir string) string {
	paths := configLookup(dir)
	return paths[len(paths)-1]
}

// configLookup returns the paths that are looked at to find the
// configuration file of the directory dir, in lookup order. The last one is
// the configuration file, if the directory has one.
func configLookup(dir string) []string {
	var paths []string
	for _, name := range DefaultConfigNames {
		path := filepath.Join(dir, name)
		paths = append(paths, path)
		if fileExists(path) {
			break
		}
	}
	return paths
}
