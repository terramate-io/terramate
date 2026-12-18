// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/terramate"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/fs"
	"github.com/terramate-io/terramate/printer"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/run/dag"
	"github.com/terramate-io/terramate/tg/internal/extract"
)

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

// LoadModule loads the Terragrunt module of the configuration file fname in
// the directory dir of the project at rootdir. It tells if the configuration
// is a module, which it is when it has a source.
//
// The modules of dependency blocks are change triggers of the module only if
// trackDependencies is set.
func LoadModule(rootdir string, dir project.Path, fname string, trackDependencies bool) (*Module, bool, error) {
	return LoadModuleWithEnv(rootdir, dir, fname, trackDependencies, Env{})
}

// LoadModuleWithEnv does what LoadModule does, in the environment env: the
// environment that Terragrunt runs with. An error of env is an error of the
// load.
func LoadModuleWithEnv(
	rootdir string, dir project.Path, fname string, trackDependencies bool, env Env,
) (*Module, bool, error) {
	return loadModule(rootdir, dir, fname, trackDependencies, env, false)
}

// loadModule does what LoadModuleWithEnv does. If createStacks is set, the
// module is loaded to create its stack: a source that cannot be determined
// is no error then, as the stack does not need it.
func loadModule(
	rootdir string, dir project.Path, fname string, trackDependencies bool, env Env, createStacks bool,
) (*Module, bool, error) {
	absDir := project.AbsPath(rootdir, dir.String())
	cfgfile := filepath.Join(absDir, fname)

	facts, err := extractor.LoadWithEnv(cfgfile, extract.Env{
		LookupEnv:    env.LookupEnv,
		Features:     env.Features,
		CreateStacks: createStacks,
	})
	if err != nil {
		return nil, false, loadError(rootdir, dir, err)
	}
	if !facts.IsModule {
		return nil, false, nil
	}
	if u := facts.UndeterminedSource; u != nil && !createStacks {
		// A source that cannot be determined is an error, as it was for the
		// embedded Terragrunt library.
		return nil, false, loadError(rootdir, dir, errors.E(u.Range, u.Reason))
	}
	unresolved := append(slices.Clip(facts.UnresolvedDependencies), facts.UnresolvedDependenciesPaths...)
	if trackDependencies && len(unresolved) > 0 {
		// The dependencies are triggers of the module, so they must be
		// known.
		dep := unresolved[0]
		return nil, false, loadError(rootdir, dir, errors.E(dep.Range, dep.Reason))
	}

	mod := &Module{
		Path:           project.PrjAbsPath(rootdir, absDir),
		ConfigFile:     project.PrjAbsPath(rootdir, cfgfile),
		Source:         facts.Source,
		FilesProcessed: map[string]struct{}{},
	}

	// A local source that is an absolute path is made relative to the module,
	// so that it is handled like the source of a Terraform module. A source
	// that does not exist stays absolute, as the embedded Terragrunt library
	// left it: change detection does not take it for a local source.
	if _, err := os.Lstat(mod.Source); err == nil && filepath.IsAbs(mod.Source) {
		src, err := filepath.EvalSymlinks(mod.Source)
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
	// The files that are included or read to load the module are parts of
	// its configuration. A file that is only read to run it, like the ones
	// that the inputs read, is not: it may be a module of its own.
	for _, file := range slices.Concat(facts.Includes, facts.LoadReads) {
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
	mod.Env = facts.Env
	return mod, true, nil
}

// loadError returns the error of the load of the module in the directory
// dir of the project at rootdir. The files of the project in it are shown
// as paths of the project, like the module.
func loadError(rootdir string, dir project.Path, err error) error {
	return errors.E(ErrParsing, withProjectPaths(rootdir, err), "module %s", dir)
}

// withProjectPaths returns err with the files of the project at rootdir as
// paths of the project, in its ranges and in its messages. err is not
// changed.
func withProjectPaths(rootdir string, err error) error {
	projectFile := func(rng hcl.Range) hcl.Range {
		if rng.Filename != "" && filepath.IsAbs(rng.Filename) && inProject(rootdir, rng.Filename) {
			rng.Filename = project.PrjAbsPath(rootdir, rng.Filename).String()
		}
		return rng
	}
	// A path in a message ends at a space or a quote.
	inMessage := regexp.MustCompile(regexp.QuoteMeta(rootdir+string(filepath.Separator)) + `[^\s"']*`)
	projectMessage := func(msg string) string {
		return inMessage.ReplaceAllStringFunc(msg, func(path string) string {
			return "/" + filepath.ToSlash(strings.TrimPrefix(path, rootdir+string(filepath.Separator)))
		})
	}
	switch e := err.(type) {
	case *errors.Error:
		c := *e
		c.FileRange = projectFile(c.FileRange)
		c.Description = projectMessage(c.Description)
		if c.Err != nil {
			c.Err = withProjectPaths(rootdir, c.Err)
		}
		return &c
	case *errors.List:
		l := errors.L()
		for _, el := range e.Errors() {
			l.Append(withProjectPaths(rootdir, el))
		}
		return l
	case *hcl.Diagnostic:
		c := *e
		c.Summary = projectMessage(c.Summary)
		c.Detail = projectMessage(c.Detail)
		if c.Subject != nil {
			subject := projectFile(*c.Subject)
			c.Subject = &subject
		}
		if c.Context != nil {
			context := projectFile(*c.Context)
			c.Context = &context
		}
		return &c
	}
	return err
}

// ScanModules scans dir looking for Terragrunt modules. It returns a list of
// modules with its "DependsOn paths" computed. It fails if the dependencies
// between the modules form a cycle.
func ScanModules(rootdir string, dir project.Path, trackDependencies bool) (Modules, error) {
	return scanModules(rootdir, dir, trackDependencies, false)
}

// ScanModulesToCreateStacks does what ScanModules does, with the dependencies
// tracked, to create the stacks of the modules. The source of a module that
// cannot be determined is no error, as the stack does not need it. A
// dependency that cannot be determined is.
func ScanModulesToCreateStacks(rootdir string, dir project.Path) (Modules, error) {
	return scanModules(rootdir, dir, true, true)
}

func scanModules(rootdir string, dir project.Path, trackDependencies, createStacks bool) (Modules, error) {
	WarnConfigEnv()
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
		mod, isRootModule, err := loadModule(rootdir, cfgdir, filepath.Base(cfgfile), trackDependencies, Env{}, createStacks)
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

	// A file that fails on its own is fine if a module includes it, or reads
	// it to load: it is then a part of the configuration of that module.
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
	if files.TgUnreadRootFile != "" {
		WarnUnreadRootFile(dir, files.TgRootFile, files.TgUnreadRootFile)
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
