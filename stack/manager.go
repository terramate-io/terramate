// Copyright 2023 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package stack

import (
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/rs/zerolog/log"
	"github.com/terramate-io/terramate/config"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/git"
	"github.com/terramate-io/terramate/printer"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/run"
	"github.com/terramate-io/terramate/run/dag"
	"github.com/terramate-io/terramate/stack/trigger"
	"github.com/terramate-io/terramate/tf"
	"github.com/terramate-io/terramate/tg"
)

type (
	// Manager is the terramate stacks manager.
	Manager struct {
		root *config.Root // whole config
		git  *git.Git

		cache struct {
			stacks       []Entry
			stacksMap    map[string]Entry
			changedFiles map[string]project.Paths // gitBaseRef -> changed files

			// changedSets are the changed files of a gitBaseRef as a set.
			changedSets map[string]cachedChangedSet
		}
	}

	// ChangeConfig is the configuration for the ListChanged method.
	ChangeConfig struct {
		BaseRef            string
		UncommittedChanges *bool
		UntrackedChanges   *bool
	}

	// Report is the report of project's stacks and the result of its default checks.
	Report struct {
		Stacks config.List[Entry]

		// Checks contains the result info of default checks.
		Checks RepoChecks
	}

	// RepoChecks contains the info of default checks.
	RepoChecks struct {
		UncommittedFiles project.Paths
		UntrackedFiles   project.Paths
	}

	// Entry is a stack entry result.
	Entry struct {
		Stack  *config.Stack
		Reason string // Reason why this entry was returned.
	}

	// moduleChangeCache holds the result of checking each local module, by
	// its absolute path, during a single ListChanged call. Without it, a
	// module shared by many stacks is parsed again for every stack.
	moduleChangeCache map[string]moduleChange

	// moduleChange is the result of checking a local module for changes.
	moduleChange struct {
		changed bool
		// childReason is the reason of the nested module call that changed.
		// It is empty if the module itself has changed files.
		childReason string
	}

	// moduleWalk guards one traversal of local module calls, started from a
	// single module call, against cycles and repeated work.
	moduleWalk struct {
		// entered holds the absolute paths, as written, of the modules
		// entered in this traversal. A module entered before is either done
		// or pending. A module whose walk was cut short by a symlink cycle
		// leaves the set again, so another route can finish it.
		entered map[string]bool
		// active holds the real paths, with symlinks resolved, of the
		// modules on the current call chain, with the entry order of the
		// module walking each. A symlink to a parent directory yields a new
		// written path on every call, so only the real path detects such a
		// cycle. A real path leaves the set when its call returns: two paths
		// to one directory can see different nested modules, so the second
		// must still be walked.
		active map[string]int
		// pending holds, in entry order, the entered modules whose result
		// depends on a module still being walked: the modules of a cycle
		// stay pending until the walk of its first module ends, as in
		// Tarjan's strongly connected components algorithm. order maps
		// each pending module to its entry order.
		pending []string
		order   map[string]int
		next    int
	}

	// walkDeps tells how the result of a module walk depends on the
	// traversal it is part of.
	walkDeps struct {
		// complete is false if the walk skipped a module in this subtree:
		// the result then depends on where the traversal started and is
		// not cached.
		complete bool
		// low is the entry order of the earliest pending module this
		// subtree skipped, or noLow.
		low int
		// cut is true if this subtree skipped a symlink path to a module
		// directory that was still being walked through another path.
		cut bool
	}
)

// noLow is the walkDeps.low of a subtree that skipped no pending module.
const noLow = math.MaxInt

// parseModules is a variable so tests can count how often files are parsed.
var parseModules = tf.ParseModules

// List errors
const (
	ErrList        errors.Kind = "listing stacks error"
	ErrListChanged errors.Kind = "listing changed stacks error"

	// ErrUndeterminedRead indicates that a Terragrunt module reads a file
	// whose path cannot be determined, so whether it changed is not known.
	ErrUndeterminedRead errors.Kind = "cannot determine the path of a file that a Terragrunt module reads"
)

var _ config.List[Entry]

// NewManager creates a new stack manager.
func NewManager(root *config.Root) *Manager {
	m := &Manager{
		root: root,
	}
	m.cache.changedFiles = make(map[string]project.Paths)
	return m
}

// NewGitAwareManager returns a stack manager that supports change detection.
func NewGitAwareManager(root *config.Root, git *git.Git) *Manager {
	m := &Manager{
		root: root,
		git:  git,
	}
	m.cache.changedFiles = make(map[string]project.Paths)
	return m
}

// List walks the basedir directory looking for terraform stacks.
// The stacks are cached and sorted lexicographicly by the directory.
func (m *Manager) List(checkRepo bool) (*Report, error) {
	allstacks, err := m.allStacks()
	if err != nil {
		return nil, err
	}
	report := &Report{
		Stacks: allstacks,
	}

	if !checkRepo {
		return report, nil
	}

	if m.git == nil || !m.git.IsRepository() {
		return report, nil
	}

	report.Checks, err = checkRepoIsClean(m.git)
	if err != nil {
		return nil, errors.E(ErrList, err)
	}
	return report, nil
}

// ListChanged lists the stacks that have changed on the current HEAD,
// compared to the main branch. This method assumes a version control
// system in place and that you are working on a branch that is not main.
// It's an error to call this method in a directory that's not
// inside a repository or a repository with no commits in it.
// It never returns cached values.
func (m *Manager) ListChanged(cfg ChangeConfig) (*Report, error) {
	logger := log.With().
		Str("action", "ListChanged()").
		Logger()

	if !m.git.IsRepository() {
		return nil, errors.E(
			ErrListChanged,
			"the path \"%s\" is not a git repository",
			m.root.HostDir(),
		)
	}

	checks, err := checkRepoIsClean(m.git)
	if err != nil {
		return nil, errors.E(ErrListChanged, err)
	}

	m.root.WarnTerragruntConfigFiles()

	var dirtyFiles project.Paths

	allowUntracked := true
	allowUncommitted := true
	gitConfig, ok := m.root.ChangeDetectionGitConfig()
	if ok {
		if gitConfig.Untracked != nil {
			allowUntracked = *gitConfig.Untracked
		}
		if gitConfig.Uncommitted != nil {
			allowUncommitted = *gitConfig.Uncommitted
		}
	}
	if cfg.UncommittedChanges != nil {
		allowUncommitted = *cfg.UncommittedChanges
	}

	if cfg.UntrackedChanges != nil {
		allowUntracked = *cfg.UntrackedChanges
	}

	if allowUncommitted {
		dirtyFiles = append(dirtyFiles, checks.UncommittedFiles...)
	}

	if allowUntracked {
		dirtyFiles = append(dirtyFiles, checks.UntrackedFiles...)
	}

	changedFiles, err := m.changedFiles(cfg.BaseRef, dirtyFiles...)
	if err != nil {
		return nil, errors.E(ErrListChanged, err)
	}

	if len(changedFiles) == 0 {
		return &Report{
			Checks: checks,
		}, nil
	}

	stackSet := map[project.Path]Entry{}
	ignoreSet := map[project.Path]struct{}{}

	for _, projpath := range changedFiles {
		logger = logger.With().
			Stringer("path", projpath).
			Logger()

		abspath := project.AbsPath(m.root.HostDir(), projpath.String())

		triggerInfo, triggeredStack, isTriggerFile, errTriggerParse := trigger.Is(m.root, projpath)
		if isTriggerFile {
			logger = logger.With().
				Stringer("trigger", triggeredStack).
				Logger()

			if _, err := os.Stat(abspath); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					logger.Debug().Msg("ignoring deleted trigger file")
					continue
				}
			}

			if errTriggerParse != nil {
				return nil, errors.E(ErrListChanged, errTriggerParse)
			}

			logger.Debug().Msg("trigger file change detected")

			if triggerInfo.Type == trigger.Ignored {
				ignoreSet[triggeredStack] = struct{}{}
				continue
			}

			if triggerInfo.Type != trigger.Changed {
				printer.Stderr.Warnf("skipping unsupported trigger type: %s", triggerInfo.Type)
				continue
			}

			cfg, found := m.root.Lookup(triggeredStack)
			if !found || !cfg.IsStack() {
				logger.Debug().Msg("trigger path is not a stack, nothing to do")
				continue
			}

			s, err := config.NewStackFromHCL(m.root.HostDir(), cfg.Node)
			if err != nil {
				return nil, errors.E(ErrListChanged, err)
			}

			stackSet[s.Dir] = Entry{
				Stack:  s,
				Reason: "stack has been triggered by: " + projpath.String(),
			}
			continue
		}

		dirname := filepath.Dir(abspath)

		if _, ok := stackSet[project.PrjAbsPath(m.root.HostDir(), dirname)]; ok {
			continue
		}

		cfgpath := project.PrjAbsPath(m.root.HostDir(), dirname)
		stackTree, found := m.root.Lookup(cfgpath)
		if !found || !stackTree.IsStack() {
			checkdir := cfgpath
			// check if any parent directory is a stack
			for checkdir.String() != "/" {
				checkdir = checkdir.Dir()
				stackTree, found = m.root.Lookup(checkdir)
				if found && stackTree.IsStack() {
					break
				}
			}
			if !found || !stackTree.IsStack() {
				continue
			}
		}

		s, err := config.NewStackFromHCL(m.root.HostDir(), stackTree.Node)
		if err != nil {
			return nil, errors.E(ErrListChanged, err)
		}

		stackSet[s.Dir] = Entry{
			Stack:  s,
			Reason: "stack has unmerged changes",
		}
	}

	allstacks, err := m.allStacks()
	if err != nil {
		return nil, err
	}

	modCache := moduleChangeCache{}

	// The errors of the Terragrunt modules are collected, so that all
	// stacks whose changes cannot be determined are reported together.
	tgErrs := errors.L()

rangeStacks:
	for _, stackEntry := range allstacks {
		stack := stackEntry.Stack
		if _, ok := stackSet[stack.Dir]; ok {
			continue
		}
		if _, ok := ignoreSet[stack.Dir]; ok {
			// The changes of the stack are ignored, so they are not
			// detected, and its modules cannot fail change detection.
			continue
		}

		if changed, ok := hasChangedWatchedFiles(stack, changedFiles); ok {
			logger.Debug().
				Stringer("stack", stack).
				Stringer("watchfile", changed).
				Msg("changed.")

			stack.IsChanged = true
			stackSet[stack.Dir] = Entry{
				Stack: stack,
				Reason: fmt.Sprintf(
					"stack changed because watched file %q changed",
					changed,
				),
			}
			continue rangeStacks
		}

		// Terraform module change detection
		err := m.filesApply(stack.Dir, func(fname string) error {
			if !hasTFExt(fname) {
				return nil
			}

			tfpath := filepath.Join(stack.HostDir(m.root), fname)

			modules, err := parseModules(tfpath)
			if err != nil {
				return errors.E(ErrListChanged, "parsing modules", err)
			}

			for _, mod := range modules {
				changed, why, err := m.tfModuleChanged(mod, stack.HostDir(m.root), cfg.BaseRef, modCache)
				if err != nil {
					return errors.E(ErrListChanged, err, "checking module %q", mod.Source)
				}

				if changed {
					logger.Debug().
						Stringer("stack", stack).
						Str("configFile", tfpath).
						Msg("Module changed.")

					stack.IsChanged = true
					stackSet[stack.Dir] = Entry{
						Stack: stack,
						Reason: fmt.Sprintf(
							"stack changed because %q changed because %s",
							mod.Source, why,
						),
					}
					return nil
				}
			}
			return nil
		})

		if err != nil {
			return nil, errors.E(ErrListChanged, "checking if Terraform module changes", err)
		}

		if !m.root.IsTerragruntChangeDetectionEnabled() {
			continue
		}

		stackTree, _ := m.root.Lookup(stack.Dir)
		if !stackTree.IsTerragruntModule() {
			continue
		}

		tgMod, err := stackTree.TerragruntModule()
		if err != nil {
			tgErrs.Append(errors.E(ErrListChanged, err, "loading Terragrunt module"))
			continue
		}

		if tgMod == nil {
			// terragrunt module is not a root module
			continue
		}
		changed, why, err := m.tgModuleChanged(stack, tgMod, cfg.BaseRef, stackSet, map[project.Path]struct{}{}, modCache)
		if err != nil {
			tgErrs.Append(errors.E(ErrListChanged, err, "checking if Terragrunt module changes"))
			continue
		}

		if changed {
			logger.Debug().
				Stringer("stack", stack).
				Str("changed", tgMod.Source).
				Msg("Terragrunt module changed.")

			stack.IsChanged = true
			stackSet[stack.Dir] = Entry{
				Stack:  stack,
				Reason: fmt.Sprintf("stack changed because module %q changed because %s", tgMod.Path, why),
			}
			continue rangeStacks
		}
	}

	if err := tgErrs.AsError(); err != nil {
		// Each error is printed, not only the first one.
		return nil, errors.D("cannot determine the changed stacks").WithError(err).WithCause(err)
	}

	for ignored := range ignoreSet {
		delete(stackSet, ignored)
	}

	changedStacks := make(config.List[Entry], 0, len(stackSet))
	for _, stack := range stackSet {
		changedStacks = append(changedStacks, stack)
	}

	sort.Sort(changedStacks)

	return &Report{
		Checks: checks,
		Stacks: changedStacks,
	}, nil
}

func (m *Manager) allStacks() ([]Entry, error) {
	var allstacks []Entry
	if m.cache.stacks != nil {
		allstacks = m.cache.stacks
	} else {
		var err error
		allstacks, err = List(m.root, m.root.Tree())
		if err != nil {
			return nil, errors.E(ErrListChanged, "searching for stacks", err)
		}
		m.cache.stacks = allstacks
		m.cache.stacksMap = make(map[string]Entry)
		for _, stack := range allstacks {
			// at this point, the stack.ID is unique (if set)
			if stack.Stack.ID != "" {
				m.cache.stacksMap[stack.Stack.ID] = stack
			}
		}
	}
	return allstacks, nil
}

// StackByID returns the stack with the given id.
func (m *Manager) StackByID(id string) (*config.Stack, bool, error) {
	if m.cache.stacksMap == nil {
		_, err := m.allStacks()
		if err != nil {
			return nil, false, err
		}
	}
	stack, ok := m.cache.stacksMap[id]
	if !ok {
		return nil, false, nil
	}
	return stack.Stack, true, nil
}

// AddWantedOf returns all wanted stacks from the given stacks.
func (m *Manager) AddWantedOf(scopeStacks config.List[*config.SortableStack]) (config.List[*config.SortableStack], error) {
	if len(scopeStacks) == 0 {
		// Nothing selected wants anything: load no stacks, as an unrelated
		// stack must not fail an empty selection.
		return scopeStacks, nil
	}
	wantsDag := dag.New[*config.Stack]()
	allstacks, err := config.LoadAllStacks(m.root, m.root.Tree())
	if err != nil {
		return nil, errors.E(err, "loading all stacks")
	}

	visited := dag.Visited{}
	sort.Sort(allstacks)
	for _, elem := range allstacks {
		err := run.BuildDAG(
			wantsDag,
			m.root,
			elem.Stack,
			"wanted_by",
			func(s config.Stack) []string { return s.WantedBy },
			"wants",
			func(s config.Stack) []string { return s.Wants },
			visited,
		)

		if err != nil {
			return nil, errors.E(err, "building wants DAG")
		}
	}

	reason, err := wantsDag.Validate()
	if err != nil {
		if errors.IsKind(err, dag.ErrCycleDetected) {
			printer.Stderr.WarnWithDetails(
				"Stack selection clauses (wants/wanted_by) have cycles",
				errors.E(reason, err),
			)
		} else {
			printer.Stderr.WarnWithDetails(
				"Stack selection clauses (wants/wanted_by) have errors",
				err,
			)
		}
	}

	var selectedStacks config.List[*config.SortableStack]
	visited = dag.Visited{}
	addStack := func(s *config.Stack) {
		if _, ok := visited[dag.ID(s.Dir.String())]; ok {
			return
		}

		visited[dag.ID(s.Dir.String())] = struct{}{}
		selectedStacks = append(selectedStacks, s.Sortable())
	}

	var pending []dag.ID
	for _, s := range scopeStacks {
		pending = append(pending, dag.ID(s.Dir().String()))
	}

	for len(pending) > 0 {
		id := pending[0]
		s, _ := wantsDag.Node(id)

		addStack(s)
		pending = pending[1:]

		ancestors := wantsDag.AncestorsOf(id)
		for _, id := range ancestors {
			if _, ok := visited[id]; !ok {
				pending = append(pending, id)
			}
		}
	}
	return selectedStacks, nil
}

func (m *Manager) filesApply(dir project.Path, apply func(fname string) error) (err error) {
	var files []string

	tree, skipped, ok := m.root.Lookup2(dir)
	if !ok && !skipped {
		panic(errors.E(errors.ErrInternal, "path is not in the config tree and not .tmskip'ed: %s", dir))
	}

	if skipped {
		// WHY: This can only happen if the user is adding a .tmskip in a modules or similar folder.
		// The user must have a .tmskip in modules for several reasons but the most common
		// are to speed up Terramate config loading or because they depend on Terraform
		// modules (from other repos) that contain stack definitions that must not be recognized
		// in this project.
		f, err := os.Open(dir.HostPath(m.root.HostDir()))
		if err != nil {
			return errors.E(err, "opening directory %q", dir)
		}

		defer func() {
			err = errors.L(err, f.Close()).AsError()
		}()

		entries, err := f.ReadDir(-1)
		if err != nil {
			return errors.E(err, "listing files of directory %q", dir)
		}

		for _, file := range entries {
			if file.IsDir() {
				continue
			}
			files = append(files, file.Name())
		}
	} else {
		files = tree.OtherFiles
	}

	for _, fname := range files {
		err := apply(fname)
		if err != nil {
			return errors.E(err, "applying operation to file %q", fname)
		}
	}
	return nil
}

// tfModuleChanged recursively check if the Terraform module mod or any of the modules it
// uses has changed. All .tf files of the module are parsed and the nested
// module calls are checked recursively. Results are memoized in cache.
func (m *Manager) tfModuleChanged(
	mod tf.Module, basedir string, gitBaseRef string, cache moduleChangeCache,
) (changed bool, why string, err error) {
	walk := &moduleWalk{
		entered: map[string]bool{},
		active:  map[string]int{},
		order:   map[string]int{},
	}
	res, _, err := m.checkTFModule(mod, basedir, gitBaseRef, walk, cache)
	if err != nil {
		return false, "", err
	}
	return res.changed, res.reason(mod.Source), nil
}

// checkTFModule implements tfModuleChanged. The walk guards the current
// traversal against cycles and repeated work. The returned deps tell how
// the result depends on the rest of the traversal.
func (m *Manager) checkTFModule(
	mod tf.Module, basedir string, gitBaseRef string, walk *moduleWalk, cache moduleChangeCache,
) (res moduleChange, deps walkDeps, err error) {
	final := walkDeps{complete: true, low: noLow}
	if !mod.IsLocal() {
		// if the source is a remote path (URL, VCS path, S3 bucket, etc) then
		// we assume it's not changed.
		return moduleChange{}, final, nil
	}

	modAbsPath := filepath.Join(basedir, mod.Source)
	rootdir := m.root.Tree().RootDir()
	if modAbsPath != rootdir && !strings.HasPrefix(modAbsPath, rootdir+string(filepath.Separator)) {
		printer.Stderr.WarnWithDetails("skipping module call outside of the root directory", errors.E(
			"module at %q references path %s (abspath %s) outside of the project root",
			basedir, mod.Source, modAbsPath,
		))
		return moduleChange{}, final, nil
	}

	// The cache key is the absolute path as written, not the symlink
	// resolved one: changed files and nested sources are matched against it,
	// so a module reached through a symlink can differ from its target.
	if cached, ok := cache[modAbsPath]; ok {
		return cached, final, nil
	}

	if walk.entered[modAbsPath] {
		// Entered before in this traversal and not cached: it is pending,
		// so this subtree depends on its walk, or it is done and its walk
		// covered its tree.
		low := noLow
		if order, ok := walk.order[modAbsPath]; ok {
			low = order
		}
		return moduleChange{}, walkDeps{low: low}, nil
	}

	modPath := project.PrjAbsPath(m.root.HostDir(), modAbsPath)

	st, err := os.Stat(modAbsPath)

	// TODO(i4k): resolve symlinks

	if err != nil || !st.IsDir() {
		return moduleChange{}, walkDeps{}, errors.E("\"source\" path %q is not a directory", modAbsPath)
	}

	changedFiles, err := m.changedFiles(gitBaseRef)
	if err != nil {
		return moduleChange{}, walkDeps{}, err
	}
	for _, changedFile := range changedFiles {
		if changedFile.HasDirPrefix(modPath.String()) {
			res = moduleChange{changed: true}
			cache[modAbsPath] = res
			return res, final, nil
		}
	}

	realPath, err := filepath.EvalSymlinks(modAbsPath)
	if err != nil {
		return moduleChange{}, walkDeps{}, errors.E(err, "resolving symlinks of module path %q", modAbsPath)
	}
	if order, ok := walk.active[realPath]; ok {
		// The directory is being walked further up the call chain: a cycle.
		// The modules walked since then are only cut short while it is.
		return moduleChange{}, walkDeps{low: order, cut: true}, nil
	}

	order := walk.next
	walk.next++
	walk.entered[modAbsPath] = true
	walk.order[modAbsPath] = order
	walk.pending = append(walk.pending, modAbsPath)
	walk.active[realPath] = order
	defer delete(walk.active, realPath)
	deps = walkDeps{complete: true, low: order}

	err = m.filesApply(modPath, func(fname string) error {
		if res.changed {
			return nil
		}
		if !hasTFExt(fname) {
			return nil
		}

		modules, err := parseModules(filepath.Join(modAbsPath, fname))
		if err != nil {
			return errors.E(err, "parsing module %q", mod.Source)
		}

		for _, mod2 := range modules {
			child, childDeps, err := m.checkTFModule(mod2, modAbsPath, gitBaseRef, walk, cache)
			if err != nil {
				return err
			}
			deps.complete = deps.complete && childDeps.complete
			deps.low = min(deps.low, childDeps.low)
			deps.cut = deps.cut || childDeps.cut

			if child.changed {
				res = moduleChange{
					changed:     true,
					childReason: child.reason(mod2.Source),
				}
				return nil
			}
		}

		return nil
	})

	if err != nil {
		return moduleChange{}, walkDeps{}, err
	}

	if deps.low == order {
		// No module walked further up was skipped: this walk ends the
		// modules pending since it was entered.
		walk.finish(modAbsPath, deps.cut)
		deps.low = noLow
		deps.cut = false
	}

	// An unchanged result is only final if nothing was skipped by the walk.
	// A changed result found after a skip may name a different path than a
	// traversal starting elsewhere would, so it is not cached either.
	if deps.complete {
		cache[modAbsPath] = res
	}
	return res, deps, nil
}

// finish ends the walk of the pending module at path and of the modules
// pending after it. If their walks cut a symlink cycle, the modules after
// path leave entered: they were cut short only because path was being
// walked, so another route that reaches them must walk them again. The
// module at path stays entered: its own walk always cuts the same cycles.
func (w *moduleWalk) finish(path string, cut bool) {
	for {
		last := w.pending[len(w.pending)-1]
		w.pending = w.pending[:len(w.pending)-1]
		delete(w.order, last)
		if last == path {
			return
		}
		if cut {
			delete(w.entered, last)
		}
	}
}

// reason renders why a changed module, called with the given source, changed.
// The source is the one written by the caller, so a cached result is
// rendered for each caller.
func (c moduleChange) reason(source string) string {
	if !c.changed {
		return ""
	}
	if c.childReason == "" {
		return fmt.Sprintf("module %q has unmerged changes", source)
	}
	why := fmt.Sprintf("%s changed because %s ", source, c.childReason)
	return fmt.Sprintf("module %q changed because %s", source, why)
}

func hasTFExt(fname string) bool {
	ext := path.Ext(fname)
	return ext == ".tf" || ext == ".tofu"
}

func (m *Manager) changedFiles(gitBaseRef string, dirtyFiles ...project.Path) (project.Paths, error) {
	_, ok := m.cache.changedFiles[gitBaseRef]
	if !ok {
		var err error

		m.cache.changedFiles[gitBaseRef], err = m.listChangedFiles(m.root.HostDir(), gitBaseRef)
		if err != nil {
			return nil, errors.E(ErrListChanged, err)
		}
	}
	m.cache.changedFiles[gitBaseRef] = append(m.cache.changedFiles[gitBaseRef], dirtyFiles...)
	return m.cache.changedFiles[gitBaseRef], nil
}

// changedSet is a set of changed files.
type changedSet map[project.Path]struct{}

// cachedChangedSet is a changedSet of the first n changed files.
type cachedChangedSet struct {
	n   int
	set changedSet
}

// changedSet returns the changed files as a set. It is built once for the
// changed files that are known.
func (m *Manager) changedSet(gitBaseRef string) (changedSet, error) {
	files, err := m.changedFiles(gitBaseRef)
	if err != nil {
		return nil, err
	}
	if cached, ok := m.cache.changedSets[gitBaseRef]; ok && cached.n == len(files) {
		return cached.set, nil
	}
	set := make(changedSet, len(files))
	for _, file := range files {
		set[file] = struct{}{}
	}
	if m.cache.changedSets == nil {
		m.cache.changedSets = map[string]cachedChangedSet{}
	}
	m.cache.changedSets[gitBaseRef] = cachedChangedSet{n: len(files), set: set}
	return set, nil
}

// tgModuleChanged tells if the Terragrunt module changed, and why. The modules
// in visited are not checked again: a module can depend on its own directory,
// and modules can depend on the directories of each other.
func (m *Manager) tgModuleChanged(
	stack *config.Stack, tgMod *tg.Module, gitBaseRef string, stackSet map[project.Path]Entry,
	visited map[project.Path]struct{}, modCache moduleChangeCache,
) (changed bool, why string, err error) {
	if _, ok := visited[tgMod.Path]; ok {
		return false, "", nil
	}
	visited[tgMod.Path] = struct{}{}

	// Whether a file whose path cannot be determined changed is not known,
	// so neither is whether the module changed.
	if err := m.undeterminedReadsError(tgMod); err != nil {
		return false, "", err
	}

	tfMod := tf.Module{Source: tgMod.Source}
	if tfMod.IsLocal() {
		modDir := project.AbsPath(m.root.HostDir(), tgMod.Path.String())
		changed, why, err := m.tfModuleChanged(tfMod, modDir, gitBaseRef, modCache)
		if err != nil {
			return false, "", errors.E(ErrListChanged, err, "checking if Terraform module changes (in Terragrunt context)")
		}
		if changed {
			return true, fmt.Sprintf("module %q changed because %s", tgMod.Path, why), nil
		}
	}

	changedFiles, err := m.changedFiles(gitBaseRef)
	if err != nil {
		return false, "", err
	}

	for _, dep := range tgMod.DependsOn {
		// if the module is a stack already detected as changed, just mark this as changed and
		// move on. Fast path.
		depTree, depTreeFound := m.root.Lookup(dep)
		if depTreeFound && depTree.IsStack() {
			if _, ok := stackSet[dep]; ok {
				return true, fmt.Sprintf("module %q changed because %q changed", tgMod.Path, dep), nil
			}
		}

		for _, changedFile := range changedFiles {
			if dep == changedFile {
				return true, fmt.Sprintf("module %q changed because %q changed", tgMod.Path, dep), nil
			}
		}

		depAbsPath := project.AbsPath(m.root.HostDir(), dep.String())
		info, err := os.Lstat(depAbsPath)
		// A path below a file does not exist either.
		missing := errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
		if err != nil && !missing {
			return false, "", errors.E(ErrListChanged, "checking if Terragrunt module changes", err)
		}
		if err == nil && !info.IsDir() {
			// if it's not a directory, then if changed it shall have been detected by the changedFiles.
			// A symbolic link is not followed: a change below its target
			// does not change the module.
			continue
		}

		// The dep is a directory, or it is gone. If it is gone, it was a
		// directory if a file in it changed: its last file was deleted.
		for _, file := range changedFiles {
			if file.HasDirPrefix(dep.String()) {
				return true, fmt.Sprintf("module %q changed because %q changed", tgMod.Path, dep), nil
			}
		}
		if missing {
			continue
		}

		// if the dep is a another Terragrunt module, check if it changed
		if depTreeFound && depTree.IsTerragruntModule() {
			depTgMod, err := depTree.TerragruntModule()
			if err != nil {
				return false, "", errors.E(ErrListChanged, "loading Terragrunt module", err)
			}
			if depTgMod == nil {
				// terragrunt module is not a root module
				continue
			}

			changed, why, err := m.tgModuleChanged(stack, depTgMod, gitBaseRef, stackSet, visited, modCache)
			if err != nil {
				return false, "", errors.E(ErrListChanged, "checking if Terragrunt module changes", err)
			}
			if changed {
				return true, fmt.Sprintf("module %q changed because %q changed because %s", tgMod.Path, dep, why), nil
			}
		}
	}

	// A file that the module looks for and that does not exist changed if
	// it was added or deleted. Then the module reads another file.
	if len(tgMod.Absent) > 0 {
		changed, err := m.changedSet(gitBaseRef)
		if err != nil {
			return false, "", err
		}
		for _, path := range tgMod.Absent {
			if _, ok := changed[path]; ok {
				return true, fmt.Sprintf("module %q changed because %q, which it looks for, was added or deleted", tgMod.Path, path), nil
			}
		}
	}

	return false, "", nil
}

// undeterminedReadsError returns an error for each place where the module
// reads a file whose path cannot be determined, or nil if there is none. The
// errors name the module and tell why the path cannot be determined. The file
// of a place in the project is shown as a path of the project.
func (m *Manager) undeterminedReadsError(tgMod *tg.Module) error {
	errs := errors.L()
	rootdir := m.root.HostDir()
	for _, read := range tgMod.UndeterminedReads {
		rng := read.Range
		if rng.Filename == rootdir || strings.HasPrefix(rng.Filename, rootdir+string(filepath.Separator)) {
			rng.Filename = project.PrjAbsPath(rootdir, rng.Filename).String()
		}
		errs.Append(errors.E(ErrUndeterminedRead, rng, "module %s: %s", tgMod.Path, read.Reason))
	}
	return errs.AsError()
}

// listChangedFiles lists all changed files in the dir directory.
func (m *Manager) listChangedFiles(dir string, gitBaseRef string) (project.Paths, error) {
	st, err := os.Stat(dir)
	if err != nil {
		return nil, errors.E(err, "stat failed on %q", dir)
	}

	if !st.IsDir() {
		return nil, errors.E("is not a directory")
	}

	dirWrapper := m.git.With().WorkingDir(dir).Wrapper()

	baseRef, err := dirWrapper.RevParse(gitBaseRef)
	if err != nil {
		return nil, errors.E(err, "getting revision %q", gitBaseRef)
	}

	headRef, err := dirWrapper.RevParse("HEAD")
	if err != nil {
		return nil, errors.E(err, "getting HEAD revision")
	}

	if baseRef == headRef {
		return project.Paths{}, nil
	}

	relpaths, err := dirWrapper.DiffNames(baseRef, headRef)
	if err != nil {
		return project.Paths{}, errors.E(err, "git diff-tree failed")
	}
	var paths project.Paths
	for _, relpath := range relpaths {
		paths = append(paths, project.PrjAbsPath(dir, filepath.Join(dir, relpath)))
	}
	return paths, nil
}

func hasChangedWatchedFiles(stack *config.Stack, changedFiles project.Paths) (project.Path, bool) {
	for _, watchFile := range stack.Watch {
		for _, file := range changedFiles {
			if file.String() == watchFile.String() {
				return watchFile, true
			}
		}
	}
	return project.Path{}, false
}

func checkRepoIsClean(g *git.Git) (RepoChecks, error) {
	untracked, uncommitted, err := g.ListDirtyFiles()
	if err != nil {
		return RepoChecks{}, errors.E(err, "listing dirty files")
	}

	var (
		prjUntracked   project.Paths
		prjUncommitted project.Paths
	)

	for _, file := range untracked {
		prjUntracked = append(prjUntracked, project.NewPath("/"+file))
	}

	for _, file := range uncommitted {
		prjUncommitted = append(prjUncommitted, project.NewPath("/"+file))
	}

	return RepoChecks{
		UntrackedFiles:   prjUntracked,
		UncommittedFiles: prjUncommitted,
	}, nil
}

// Dir returns the directory of the entry
func (e Entry) Dir() project.Path {
	return e.Stack.Dir
}
