// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/terramate"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/fs"
	"github.com/terramate-io/terramate/printer"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/run/dag"
	"github.com/terramate-io/terramate/tg/internal/extract"
)

// ErrDependencyCycle indicates that the dependencies of Terragrunt modules
// form a cycle.
const ErrDependencyCycle errors.Kind = "Terragrunt dependency cycle"

// UndeterminedRead is a place in the configuration of a module that reads a
// file whose path Terramate cannot determine. Whether such a module is
// affected by a change of files is not known.
type UndeterminedRead struct {
	// Range is the place in the configuration.
	Range hcl.Range `json:"range"`

	// Reason tells why the path is not known.
	Reason string `json:"reason"`
}

// Warning is about a place in the configuration of a module that Terramate
// accepts and some Terragrunt versions reject.
type Warning struct {
	// Range is the place in the configuration.
	Range hcl.Range

	// Message tells what is wrong and how to fix it.
	Message string
}

// warned are the warnings that are printed, so that each is printed once,
// however often its module is loaded.
var warned sync.Map // string -> struct{}

// printWarnings prints the warnings of the module that are not printed yet.
// A file in the project is shown as a path of the project.
func printWarnings(rootdir string, warnings []Warning) {
	for _, w := range warnings {
		file := w.Range.Filename
		if inProject(rootdir, file) {
			file = project.PrjAbsPath(rootdir, file).String()
		}
		msg := fmt.Sprintf("%s:%d: %s", file, w.Range.Start.Line, w.Message)
		key := fmt.Sprintf("%s:%d: %s", w.Range.Filename, w.Range.Start.Line, w.Message)
		if _, loaded := warned.LoadOrStore(key, struct{}{}); !loaded {
			printer.Stderr.Warn(msg)
		}
	}
}

// UnresolvedDependency is a place in the configuration of a module where a
// dependency cannot be determined.
type UnresolvedDependency struct {
	// Range is the place in the configuration.
	Range hcl.Range

	// Reason tells why the dependency is not known.
	Reason string

	// DependencyBlock tells if the dependency is a dependency block,
	// whose outputs the module can read. Otherwise it is a path of
	// dependencies.paths, which only orders the module.
	DependencyBlock bool
}

// Env is the environment that Terragrunt runs with, where it differs from
// the environment of Terramate.
type Env struct {
	// Vars are environment variables that are set in addition to the ones
	// of Terramate, or instead of them.
	Vars map[string]string

	// Features are the feature flags that the command line of Terragrunt
	// sets, as KEY=VALUE.
	Features []string
}

// The directories that hold no Terragrunt modules of a project.
const (
	terragruntCacheDir = ".terragrunt-cache"
	terraformDataDir   = ".terraform"
)

// extractor reads the Terragrunt configurations. It is shared, so that each
// file is parsed once per command.
var extractor = extract.New()

// localSource returns the relative path rel as the source of a local module.
// The source of a local module starts with "./" or "../", also on Windows, so
// a path at or below the directory of the module gets the prefix "./".
func localSource(rel string) string {
	rel = filepath.ToSlash(rel)
	switch {
	case rel == "." || rel == "..":
		return rel + "/"
	case strings.HasPrefix(rel, "../"):
		return rel
	default:
		return "./" + rel
	}
}

// loadModuleWithExtractor does what LoadModule does, without the Terragrunt
// library.
func loadModuleWithExtractor(rootdir string, dir project.Path, fname string, trackDependencies bool) (*Module, bool, error) {
	return loadModuleWithEnv(rootdir, dir, fname, trackDependencies, Env{})
}

// loadModuleWithEnv does what loadModuleWithExtractor does, in the
// environment that env changes.
func loadModuleWithEnv(
	rootdir string, dir project.Path, fname string, trackDependencies bool, env Env,
) (*Module, bool, error) {
	absDir := project.AbsPath(rootdir, dir.String())
	cfgfile := filepath.Join(absDir, fname)

	facts, err := extractor.LoadWithEnv(cfgfile, extract.Env{Vars: env.Vars, Features: env.Features})
	if err != nil {
		return nil, false, errors.E(ErrParsing, err, "parsing module at %s", absDir)
	}
	if !facts.IsModule {
		return nil, false, nil
	}
	unresolved := append(slices.Clip(facts.UnresolvedDependencies), facts.UnresolvedDependenciesPaths...)
	if trackDependencies && len(unresolved) > 0 {
		// The dependencies are triggers of the module, so they must be
		// known.
		dep := unresolved[0]
		return nil, false, errors.E(ErrParsing, errors.E(dep.Range, dep.Reason), "parsing module at %s", absDir)
	}

	mod := &Module{
		Path:           project.PrjAbsPath(rootdir, absDir),
		ConfigFile:     project.PrjAbsPath(rootdir, cfgfile),
		Source:         facts.Source,
		FilesProcessed: map[string]struct{}{},
	}
	if u := facts.UndeterminedSource; u != nil {
		file := u.Range.Filename
		if inProject(rootdir, file) {
			file = project.PrjAbsPath(rootdir, file).String()
		}
		mod.SourceUnknown = fmt.Sprintf("%s:%d,%d: %s", file, u.Range.Start.Line, u.Range.Start.Column, u.Reason)
	}

	// A local source that is an absolute path is made relative to the module,
	// so that it is handled like the source of a Terraform module. This holds
	// for a source that does not exist too, as for a relative one: change
	// detection then sees the files that are added or deleted there.
	if filepath.IsAbs(mod.Source) {
		src, err := evalExistingSymlinks(mod.Source)
		if err != nil {
			return nil, true, errors.E(err, "evaluating symlinks in %q", mod.Source)
		}
		realDir, err := filepath.EvalSymlinks(absDir)
		if err != nil {
			return nil, true, errors.E(err, "evaluating symlinks in %q", absDir)
		}
		if rel, err := filepath.Rel(realDir, src); err == nil {
			mod.Source = localSource(rel)
		} else {
			// The source is on another volume, which is outside of the
			// project, so change detection does not track it.
			printer.Stderr.WarnWithDetails(
				"Terramate change detection cannot track files outside the project. Ignoring",
				errors.E("The source(%q) of the module %s is outside project root %q", mod.Source, mod.Path, rootdir),
			)
		}
	}

	dependsOn := map[project.Path]struct{}{}
	for _, file := range slices.Concat(facts.Includes, facts.Reads) {
		if file == cfgfile {
			continue
		}
		if !inProject(rootdir, file) {
			printer.Stderr.WarnWithDetails(
				"Terramate change detection cannot track files outside the project. Ignoring",
				errors.E("The file(%q) is outside project root %q", file, rootdir),
			)
			continue
		}
		dependsOn[project.PrjAbsPath(rootdir, file)] = struct{}{}
	}

	for _, depDir := range facts.Dependencies {
		if !inProject(rootdir, depDir) {
			warnDependencyOutsideProject(mod, depDir, "dependency.config_path")
			continue
		}
		dep := project.PrjAbsPath(rootdir, depDir)
		if trackDependencies {
			dependsOn[dep] = struct{}{}
		}
		mod.After = append(mod.After, dep)
		mod.DependencyBlocks = append(mod.DependencyBlocks, dep)
	}
	// The dependencies that only other Terragrunt versions have are change
	// triggers, and do not order the module.
	for _, depDir := range facts.OtherDependencies {
		if trackDependencies && inProject(rootdir, depDir) {
			dependsOn[project.PrjAbsPath(rootdir, depDir)] = struct{}{}
		}
	}
	for _, depDir := range facts.DependenciesPaths {
		if !inProject(rootdir, depDir) {
			warnDependencyOutsideProject(mod, depDir, "dependencies.paths")
			continue
		}
		mod.After = append(mod.After, project.PrjAbsPath(rootdir, depDir))
	}

	for path := range dependsOn {
		mod.DependsOn = append(mod.DependsOn, path)
	}
	// Only the included files are parts of the configuration of the module.
	// A file that the module reads is not: it may be a module of its own.
	for _, file := range facts.Includes {
		if inProject(rootdir, file) {
			mod.FilesProcessed[project.AbsPath(rootdir, project.PrjAbsPath(rootdir, file).String())] = struct{}{}
		}
	}
	mod.DependsOn.Sort()
	mod.After = sortedUnique(mod.After)
	mod.DependencyBlocks = sortedUnique(mod.DependencyBlocks)

	// A file outside of the project is in no change, so it is left out
	// without a warning.
	for _, file := range facts.Absent {
		if inProject(rootdir, file) {
			mod.Absent = append(mod.Absent, project.PrjAbsPath(rootdir, file))
		}
	}

	for _, read := range facts.Undetermined {
		mod.UndeterminedReads = append(mod.UndeterminedReads, UndeterminedRead{
			Range:  read.Range,
			Reason: read.Reason,
		})
	}
	for i, dep := range unresolved {
		mod.UnresolvedDependencies = append(mod.UnresolvedDependencies, UnresolvedDependency{
			Range:           dep.Range,
			Reason:          dep.Reason,
			DependencyBlock: i < len(facts.UnresolvedDependencies),
		})
	}
	// A dependency block of only other Terragrunt versions that cannot be
	// determined leaves the dependency blocks of these versions incomplete.
	// It orders nothing, and any change changes the module, so it does not
	// fail a load that tracks the dependencies.
	for _, dep := range facts.OtherUnresolvedDependencies {
		mod.UnresolvedDependencies = append(mod.UnresolvedDependencies, UnresolvedDependency{
			Range:           dep.Range,
			Reason:          dep.Reason,
			DependencyBlock: true,
		})
	}
	mod.Env = facts.Env
	mod.RunsCommands = facts.RunsCommands
	for _, w := range facts.Warnings {
		mod.Warnings = append(mod.Warnings, Warning{Range: w.Range, Message: w.Message})
	}
	printWarnings(rootdir, mod.Warnings)
	return mod, true, nil
}

// scanModulesWithExtractor does what ScanModules does, without the Terragrunt
// library.
func scanModulesWithExtractor(rootdir string, dir project.Path, trackDependencies bool) (Modules, error) {
	absDir := project.AbsPath(rootdir, dir.String())
	cfgfiles, err := findConfigFiles(absDir)
	if err != nil {
		return nil, errors.E(err, "scanning Terragrunt modules")
	}
	sort.Strings(cfgfiles)

	var modules Modules
	fileErrs := map[string]error{}
	filesProcessed := map[string]struct{}{}
	for _, cfgfile := range cfgfiles {
		cfgdir := project.PrjAbsPath(rootdir, filepath.Dir(cfgfile))
		mod, isRootModule, err := loadModuleWithExtractor(rootdir, cfgdir, filepath.Base(cfgfile), trackDependencies)
		if err != nil {
			fileErrs[cfgfile] = err
			continue
		}
		if !isRootModule {
			continue
		}
		for file := range mod.FilesProcessed {
			filesProcessed[file] = struct{}{}
		}
		modules = append(modules, mod)
	}

	// A file that fails on its own is fine if a module includes it: it is
	// then a part of the configuration of that module.
	errs := errors.L()
	for _, cfgfile := range cfgfiles {
		if _, ok := filesProcessed[cfgfile]; !ok {
			errs.Append(fileErrs[cfgfile])
		}
	}
	if err := errs.AsError(); err != nil {
		return nil, err
	}

	sort.Slice(modules, func(i, j int) bool {
		return modules[i].Path.String() < modules[j].Path.String()
	})
	if err := checkDependencyCycles(modules); err != nil {
		return nil, err
	}
	return modules, nil
}

// checkDependencyCycles returns an error if the dependencies between the
// modules form a cycle.
func checkDependencyCycles(modules Modules) error {
	graph := dag.New[*Module]()
	scanned := map[project.Path]struct{}{}
	for _, mod := range modules {
		scanned[mod.Path] = struct{}{}
	}
	for _, mod := range modules {
		var after []dag.ID
		for _, dep := range mod.After {
			// A dependency outside of the scanned directory is not a node.
			if _, ok := scanned[dep]; ok {
				after = append(after, dag.ID(dep.String()))
			}
		}
		if err := graph.AddNode(dag.ID(mod.Path.String()), mod, nil, after); err != nil {
			return errors.E(err, "checking the dependencies of module %s", mod.Path)
		}
	}
	if reason, err := graph.Validate(); err != nil {
		return errors.E(ErrDependencyCycle, "Found a dependency cycle between modules: %s", reason)
	}
	return nil
}

// findConfigFiles returns the Terragrunt configuration files of the modules
// in the directory dir and below it.
func findConfigFiles(dir string) ([]string, error) {
	if !mayHoldModules(dir) {
		return nil, nil
	}
	files, err := fs.ListTerramateFiles(dir)
	if err != nil {
		return nil, errors.E(err, "listing terragrunt config files in %s", dir)
	}
	if slices.Contains(files.Skipped, terramate.SkipFilename) {
		return nil, nil
	}

	var cfgfiles []string
	if files.TgRootFile != "" {
		cfgfiles = append(cfgfiles, filepath.Join(dir, files.TgRootFile))
	}
	for _, subdir := range files.Dirs {
		found, err := findConfigFiles(filepath.Join(dir, subdir))
		if err != nil {
			return nil, err
		}
		cfgfiles = append(cfgfiles, found...)
	}
	return cfgfiles, nil
}

// mayHoldModules tells if the directory dir can hold Terragrunt modules of
// the project. The directories that Terragrunt and Terraform download to do
// not.
func mayHoldModules(dir string) bool {
	if hasPathElems(dir, terragruntCacheDir) {
		return false
	}
	dataDir := os.Getenv("TF_DATA_DIR")
	if dataDir == "" {
		dataDir = terraformDataDir
	}
	if filepath.IsAbs(dataDir) {
		return !inProject(filepath.Clean(dataDir), dir)
	}
	return !hasPathElems(dir, dataDir)
}

// hasPathElems tells if path contains the elements of the relative path sub,
// one after the other.
func hasPathElems(path, sub string) bool {
	elems := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	subElems := strings.Split(filepath.ToSlash(filepath.Clean(sub)), "/")
	for i := 0; i+len(subElems) <= len(elems); i++ {
		if slices.Equal(elems[i:i+len(subElems)], subElems) {
			return true
		}
	}
	return false
}

// inProject tells if the absolute path is the directory dir or inside of it.
func inProject(dir, abspath string) bool {
	if abspath == dir {
		return true
	}
	if !strings.HasSuffix(dir, string(filepath.Separator)) { // accounts for dir=/
		dir += string(filepath.Separator)
	}
	return strings.HasPrefix(abspath, dir)
}

// sortedUnique returns the paths sorted and without duplicates.
func sortedUnique(paths project.Paths) project.Paths {
	if len(paths) == 0 {
		return nil
	}
	paths.Sort()
	return slices.Compact(paths)
}

// evalExistingSymlinks returns the absolute path with the symbolic links
// evaluated in the longest part of it that exists. The rest of the path does
// not exist, so it has no links.
func evalExistingSymlinks(path string) (string, error) {
	path = filepath.Clean(path)
	var missing []string
	existing := path
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			// Not even the root exists, as a volume on Windows may not.
			return path, nil
		}
		missing = append(missing, filepath.Base(existing))
		existing = parent
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", err
	}
	slices.Reverse(missing)
	return filepath.Join(append([]string{resolved}, missing...)...), nil
}
