// Copyright 2023 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package stack

import (
	"fmt"
	"io/fs"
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

			// undeterminedReads are the Terragrunt modules that were already
			// warned about, because they read files whose paths are not known.
			undeterminedReads map[project.Path]struct{}

			// stackFiles are the Terragrunt stack files that were already
			// warned about.
			stackFiles map[project.Path]struct{}

			// unknownEnvModules are the stacks that were already warned
			// about, because their Terragrunt modules are not known in
			// their environments.
			unknownEnvModules map[project.Path]struct{}

			// unknownSources are the Terragrunt modules that were already
			// warned about, because their sources are not known.
			unknownSources map[project.Path]struct{}

			// missingSources are the Terragrunt modules that were already
			// warned about, because their local sources are not
			// directories.
			missingSources map[project.Path]struct{}

			// realRootDir is the root directory with its symbolic links
			// evaluated.
			realRootDir string

			// dirs are the directories that the dependencies of
			// Terragrunt modules resolve to.
			dirs map[project.Path]resolvedDir
		}
	}

	// resolvedDir is the directory in the project that a path resolves to,
	// following symbolic links.
	resolvedDir struct {
		path  project.Path
		isDir bool
		// gone is true if the path is a link to a directory in the project
		// that does not exist, e.g. because its last file was deleted.
		gone bool
		// unresolved is true if the links of the path cannot be followed,
		// e.g. because they loop. What is read there is not known.
		unresolved bool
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
)

// List errors
const (
	ErrList        errors.Kind = "listing stacks error"
	ErrListChanged errors.Kind = "listing changed stacks error"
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

rangeStacks:
	for _, stackEntry := range allstacks {
		stack := stackEntry.Stack
		if _, ok := stackSet[stack.Dir]; ok {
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

			modules, err := tf.ParseModules(tfpath)
			if err != nil {
				return errors.E(ErrListChanged, "parsing modules", err)
			}

			for _, mod := range modules {
				changed, why, err := m.tfModuleChanged(mod, stack.HostDir(m.root), cfg.BaseRef, make(map[string]bool))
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
		if stackTree.HasTerragruntStackFile() {
			// Terramate does not read Terragrunt stack files yet, so it cannot
			// tell which units, modules and files the stack uses. Any change
			// can change the stack.
			stackFile := project.NewPath(path.Join(stack.Dir.String(), config.TerragruntStackFile))
			m.warnTerragruntStackFile(stack.Dir, stackFile)
			stack.IsChanged = true
			stackSet[stack.Dir] = Entry{
				Stack:  stack,
				Reason: fmt.Sprintf("stack changed because Terramate does not read the Terragrunt stack file %q", stackFile),
			}
			continue rangeStacks
		}

		if !stackTree.IsTerragruntModule() {
			continue
		}

		tgMod, err := stackTree.TerragruntModule()
		if errors.IsKind(err, config.ErrTerragruntEnv) {
			m.warnUnknownEnvModule(stack.Dir, err)
			stack.IsChanged = true
			stackSet[stack.Dir] = Entry{
				Stack:  stack,
				Reason: fmt.Sprintf("stack changed because its Terragrunt module is not known in its environment: %s", err),
			}
			continue rangeStacks
		}
		if err != nil {
			return nil, errors.E(ErrListChanged, err, "loading Terragrunt module")
		}

		if tgMod == nil {
			// terragrunt module is not a root module
			continue
		}
		changed, why, err := m.tgModuleChanged(stack, tgMod, cfg.BaseRef, stackSet, map[project.Path]struct{}{})
		if err != nil {
			return nil, errors.E(ErrListChanged, err, "checking if Terragrunt module changes")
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
// uses has changed. All .tf files of the module are parsed and this function is
// called recursively. The visited keep track of the modules already parsed to
// avoid infinite loops.
func (m *Manager) tfModuleChanged(
	mod tf.Module, basedir string, gitBaseRef string, visited map[string]bool,
) (changed bool, why string, err error) {
	if _, ok := visited[mod.Source]; ok {
		return false, "", nil
	}

	if !mod.IsLocal() {
		// if the source is a remote path (URL, VCS path, S3 bucket, etc) then
		// we assume it's not changed.
		return false, "", nil
	}

	modAbsPath := filepath.Join(basedir, mod.Source)
	rootdir := m.root.Tree().RootDir()
	if modAbsPath != rootdir && !strings.HasPrefix(modAbsPath, rootdir+string(filepath.Separator)) {
		printer.Stderr.WarnWithDetails("skipping module call outside of the root directory", errors.E(
			"module at %q references path %s (abspath %s) outside of the project root",
			basedir, mod.Source, modAbsPath,
		))
		return false, "", nil
	}
	modPath := project.PrjAbsPath(m.root.HostDir(), modAbsPath)

	st, err := os.Stat(modAbsPath)

	// TODO(i4k): resolve symlinks

	if err != nil || !st.IsDir() {
		return false, "", errors.E("\"source\" path %q is not a directory", modAbsPath)
	}

	changedFiles, err := m.changedFiles(gitBaseRef)
	if err != nil {
		return false, "", err
	}
	for _, changedFile := range changedFiles {
		if changedFile.HasDirPrefix(modPath.String()) {
			return true, fmt.Sprintf("module %q has unmerged changes", mod.Source), nil
		}
	}

	visited[mod.Source] = true

	err = m.filesApply(modPath, func(fname string) error {
		if changed {
			return nil
		}
		if !hasTFExt(fname) {
			return nil
		}

		modules, err := tf.ParseModules(filepath.Join(modAbsPath, fname))
		if err != nil {
			return errors.E(err, "parsing module %q", mod.Source)
		}

		for _, mod2 := range modules {
			var reason string

			changed, reason, err = m.tfModuleChanged(mod2, modAbsPath, gitBaseRef, visited)
			if err != nil {
				return err
			}

			if changed {
				why = fmt.Sprintf("%s%s changed because %s ", why, mod.Source, reason)
				return nil
			}
		}

		return nil
	})

	if err != nil {
		return false, "", err
	}

	return changed, fmt.Sprintf("module %q changed because %s", mod.Source, why), nil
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
	visited map[project.Path]struct{},
) (changed bool, why string, err error) {
	if _, ok := visited[tgMod.Path]; ok {
		return false, "", nil
	}
	visited[tgMod.Path] = struct{}{}

	if tgMod.SourceUnknown != "" {
		changed, why := m.unknownSourceChanged(tgMod)
		return changed, why, nil
	}

	tfMod := tf.Module{Source: tgMod.Source}
	if tfMod.IsLocal() {
		modDir := project.AbsPath(m.root.HostDir(), tgMod.Path.String())
		if src, ok := m.notDirSource(modDir, tgMod.Source); ok {
			return m.notDirSourceChanged(tgMod, src, gitBaseRef)
		}
		changed, why, err := m.tfModuleChanged(tfMod, modDir, gitBaseRef, make(map[string]bool))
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
		if depTreeFound {
			if changed, why := stackChanged(tgMod, dep, dep, depTree, stackSet); changed {
				return true, why, nil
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
		if err == nil && !info.IsDir() && info.Mode()&fs.ModeSymlink == 0 {
			// if it's not a directory, then if changed it shall have been detected by the changedFiles.
			continue
		}

		// Git reports a change in a directory read through a symbolic
		// link at the path of the target, so the files of the target are
		// checked too.
		dirs := []project.Path{dep}
		gone := missing
		if !missing {
			r, err := m.resolveDir(dep, depAbsPath)
			if err != nil {
				return false, "", errors.E(ErrListChanged, "checking if Terragrunt module changes", err)
			}
			switch {
			case r.unresolved:
				return true, fmt.Sprintf("module %q reads %q, whose symbolic links Terramate cannot resolve", tgMod.Path, dep), nil
			case r.gone:
				// A link to a directory that is gone: a file deleted there
				// is a change.
				dirs = append(dirs, r.path)
				gone = true
			case !r.isDir:
				continue
			case r.path != dep:
				target := r.path
				dirs = append(dirs, target)
				if targetTree, ok := m.root.Lookup(target); ok {
					depTree, depTreeFound = targetTree, true
					if changed, why := stackChanged(tgMod, dep, target, depTree, stackSet); changed {
						return true, why, nil
					}
				}
			}
		}

		// The dep is a directory, or it is gone. If it is gone, it was a
		// directory if a file in it changed: its last file was deleted. The
		// same holds for the target of a link that is gone.
		for _, file := range changedFiles {
			for _, dir := range dirs {
				if file.HasDirPrefix(dir.String()) {
					return true, fmt.Sprintf("module %q changed because %q changed", tgMod.Path, dep), nil
				}
			}
		}
		if gone {
			continue
		}

		// if the dep is a another Terragrunt module, check if it changed
		if depTreeFound && depTree.IsTerragruntModule() {
			depTgMod, err := depTree.TerragruntModule()
			if errors.IsKind(err, config.ErrTerragruntEnv) {
				m.warnUnknownEnvModule(dep, err)
				return true, fmt.Sprintf("module %q depends on %q, whose Terragrunt module is not known in its environment", tgMod.Path, dep), nil
			}
			if err != nil {
				return false, "", errors.E(ErrListChanged, "loading Terragrunt module", err)
			}
			if depTgMod == nil {
				// terragrunt module is not a root module
				continue
			}

			changed, why, err := m.tgModuleChanged(stack, depTgMod, gitBaseRef, stackSet, visited)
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

	if len(tgMod.UndeterminedReads) > 0 {
		// Terramate does not know all the files that the module reads, so it
		// cannot tell that the module did not change.
		m.warnUndeterminedReads(tgMod)
		read := tgMod.UndeterminedReads[0]
		return true, fmt.Sprintf("module %q reads a file whose path cannot be determined (%s: %s)",
			tgMod.Path, m.undeterminedReadPosition(read), read.Reason), nil
	}

	return false, "", nil
}

// stackChanged tells if the module tgMod changed because it reads dep, whose
// directory is dir, and the stack there changed, and why. A stack in
// stackSet changed. A stack with a Terragrunt stack file changes with any
// change, even if ListChanged has not checked it yet.
func stackChanged(
	tgMod *tg.Module, dep, dir project.Path, tree *config.Tree, stackSet map[project.Path]Entry,
) (changed bool, why string) {
	if !tree.IsStack() {
		return false, ""
	}
	if _, ok := stackSet[dir]; ok {
		return true, fmt.Sprintf("module %q changed because %q changed", tgMod.Path, dep)
	}
	if tree.HasTerragruntStackFile() {
		return true, fmt.Sprintf("module %q changed because %q has a Terragrunt stack file, which Terramate does not read", tgMod.Path, dep)
	}
	return false, ""
}

// notDirSource returns the project path of the local source of the Terragrunt
// module in modDir, and true, if the source is in the project and is not a
// directory: it does not exist, or it is a file.
func (m *Manager) notDirSource(modDir, source string) (project.Path, bool) {
	srcAbsPath := filepath.Join(modDir, source)
	rootdir := m.root.HostDir()
	if srcAbsPath != rootdir && !strings.HasPrefix(srcAbsPath, rootdir+string(filepath.Separator)) {
		// tfModuleChanged warns that it does not track it.
		return project.Path{}, false
	}
	info, err := os.Stat(srcAbsPath)
	// A path below a file does not exist either.
	missing := errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
	if missing || (err == nil && !info.IsDir()) {
		return project.PrjAbsPath(rootdir, srcAbsPath), true
	}
	return project.Path{}, false
}

// resolveDir returns the directory in the project that dep, which exists at
// depAbsPath, resolves to when its symbolic links are followed. It is dep if
// the path has no link. isDir is false if dep is not a directory, or is a
// link to a directory outside of the project, which change detection does
// not track. gone is true if dep is a link to a path in the project that
// does not exist. unresolved is true if its links cannot be followed.
func (m *Manager) resolveDir(dep project.Path, depAbsPath string) (resolvedDir, error) {
	if r, ok := m.cache.dirs[dep]; ok {
		return r, nil
	}
	r, err := m.evalDir(dep, depAbsPath)
	if err != nil {
		return resolvedDir{}, err
	}
	if m.cache.dirs == nil {
		m.cache.dirs = map[project.Path]resolvedDir{}
	}
	m.cache.dirs[dep] = r
	return r, nil
}

func (m *Manager) evalDir(dep project.Path, depAbsPath string) (resolvedDir, error) {
	rootdir := m.cache.realRootDir
	if rootdir == "" {
		var err error
		rootdir, err = filepath.EvalSymlinks(m.root.HostDir())
		if err != nil {
			return resolvedDir{}, errors.E(err, "evaluating symlinks in %q", m.root.HostDir())
		}
		m.cache.realRootDir = rootdir
	}
	inProject := func(path string) bool {
		return path == rootdir || strings.HasPrefix(path, rootdir+string(filepath.Separator))
	}

	resolved, err := filepath.EvalSymlinks(depAbsPath)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		// A link to nothing. Its target is gone, e.g. a directory whose
		// last file was deleted, and a file deleted there is a change.
		target, ok := danglingTarget(depAbsPath)
		if !ok || !inProject(target) {
			return resolvedDir{}, nil
		}
		return resolvedDir{path: project.PrjAbsPath(rootdir, target), gone: true}, nil
	}
	if err != nil {
		// The links loop, or one cannot be read. Terramate cannot tell
		// what the module reads there, nor what it read before a link
		// changed.
		printer.Stderr.WarnWithDetails(
			"Terramate change detection cannot resolve a symbolic link. Marking the module as changed",
			errors.E(err, "The path %s cannot be resolved", dep),
		)
		return resolvedDir{unresolved: true}, nil
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return resolvedDir{}, errors.E(err, "checking %q", resolved)
	}
	if !info.IsDir() {
		return resolvedDir{}, nil
	}

	if !inProject(resolved) {
		printer.Stderr.WarnWithDetails(
			"Terramate change detection cannot track files outside the project. Ignoring",
			errors.E("The directory %s links to %q, which is outside project root %q", dep, resolved, rootdir),
		)
		return resolvedDir{}, nil
	}
	return resolvedDir{path: project.PrjAbsPath(rootdir, resolved), isDir: true}, nil
}

// danglingTarget returns the path that the link at path points to, whose
// target does not exist, with the links of its existing part followed. It
// returns false if path is no link.
func danglingTarget(path string) (string, bool) {
	link, err := os.Readlink(path)
	if err != nil {
		return "", false
	}
	if !filepath.IsAbs(link) {
		link = filepath.Join(filepath.Dir(path), link)
	}
	// Follow the links of the part of the target that exists: the rest
	// does not exist, so it has no links.
	existing, rest := filepath.Clean(link), ""
	for {
		resolved, err := filepath.EvalSymlinks(existing)
		if err == nil {
			return filepath.Join(resolved, rest), true
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", false
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
}

// notDirSourceChanged tells why the Terragrunt module, whose local source src
// is not a directory, changed. A file added or deleted there is a change of
// the module, as when the source was deleted. Else Terramate cannot tell what
// the module runs, so it marks it as changed and warns.
func (m *Manager) notDirSourceChanged(
	tgMod *tg.Module, src project.Path, gitBaseRef string,
) (changed bool, why string, err error) {
	changedFiles, err := m.changedFiles(gitBaseRef)
	if err != nil {
		return false, "", err
	}
	for _, file := range changedFiles {
		if file.HasDirPrefix(src.String()) {
			return true, fmt.Sprintf("module %q changed because its source %q changed", tgMod.Path, tgMod.Source), nil
		}
	}

	if _, ok := m.cache.missingSources[tgMod.Path]; !ok {
		if m.cache.missingSources == nil {
			m.cache.missingSources = map[project.Path]struct{}{}
		}
		m.cache.missingSources[tgMod.Path] = struct{}{}
		printer.Stderr.WarnWithDetails(
			"Terramate change detection cannot find the source of a Terragrunt module. Marking the module as changed",
			errors.E("The source(%q) of the Terragrunt module %s is not a directory", tgMod.Source, tgMod.Path),
		)
	}
	return true, fmt.Sprintf("module %q has a source %q that is not a directory", tgMod.Path, tgMod.Source), nil
}

// unknownSourceChanged warns, once per module, that the source of the
// Terragrunt module is not known, and tells why the module is marked as
// changed: Terramate cannot tell what the module runs.
func (m *Manager) unknownSourceChanged(tgMod *tg.Module) (changed bool, why string) {
	if _, ok := m.cache.unknownSources[tgMod.Path]; !ok {
		if m.cache.unknownSources == nil {
			m.cache.unknownSources = map[project.Path]struct{}{}
		}
		m.cache.unknownSources[tgMod.Path] = struct{}{}
		printer.Stderr.WarnWithDetails(
			"Terramate change detection cannot determine the source of a Terragrunt module. Marking the module as changed",
			errors.E("The source of the Terragrunt module %s is not known at %s", tgMod.Path, tgMod.SourceUnknown),
		)
	}
	return true, fmt.Sprintf("module %q has a source that cannot be determined (%s)", tgMod.Path, tgMod.SourceUnknown)
}

// warnUndeterminedReads warns, once per module, that the Terragrunt module
// reads files whose paths are not known.
func (m *Manager) warnUndeterminedReads(tgMod *tg.Module) {
	if _, ok := m.cache.undeterminedReads[tgMod.Path]; ok {
		return
	}
	if m.cache.undeterminedReads == nil {
		m.cache.undeterminedReads = map[project.Path]struct{}{}
	}
	m.cache.undeterminedReads[tgMod.Path] = struct{}{}

	for _, read := range tgMod.UndeterminedReads {
		printer.Stderr.WarnWithDetails(
			"Terramate change detection cannot determine a file that a Terragrunt module reads. Marking the module as changed",
			errors.E("The Terragrunt module %s reads a file whose path is not known at %s: %s",
				tgMod.Path, m.undeterminedReadPosition(read), read.Reason),
		)
	}
}

// warnTerragruntStackFile warns, once per file, that Terramate does not read
// the Terragrunt stack file of a stack.
func (m *Manager) warnTerragruntStackFile(stackDir, stackFile project.Path) {
	if _, ok := m.cache.stackFiles[stackFile]; ok {
		return
	}
	if m.cache.stackFiles == nil {
		m.cache.stackFiles = map[project.Path]struct{}{}
	}
	m.cache.stackFiles[stackFile] = struct{}{}

	printer.Stderr.WarnWithDetails(
		"Terramate does not read Terragrunt stack files yet. Marking the stack as changed",
		errors.E("The stack %s has the Terragrunt stack file %s. Terramate cannot tell which units, modules and files it uses, "+
			"so the stack is marked as changed if any file changed.", stackDir, stackFile),
	)
}

// warnUnknownEnvModule warns, once per stack, that the Terragrunt module of
// the stack is not known in the environment that Terramate runs Terragrunt
// with in the stack.
func (m *Manager) warnUnknownEnvModule(dir project.Path, err error) {
	if _, ok := m.cache.unknownEnvModules[dir]; ok {
		return
	}
	if m.cache.unknownEnvModules == nil {
		m.cache.unknownEnvModules = map[project.Path]struct{}{}
	}
	m.cache.unknownEnvModules[dir] = struct{}{}
	printer.Stderr.WarnWithDetails(
		"Terramate change detection cannot load the Terragrunt module of a stack in its environment. Marking the stack as changed",
		err,
	)
}

// undeterminedReadPosition returns the place of the read in the
// configuration, with the file as a path of the project if it is in it.
func (m *Manager) undeterminedReadPosition(read tg.UndeterminedRead) string {
	file := read.Range.Filename
	rootdir := m.root.HostDir()
	if file == rootdir || strings.HasPrefix(file, rootdir+string(filepath.Separator)) {
		file = project.PrjAbsPath(rootdir, file).String()
	}
	return fmt.Sprintf("%s:%d,%d", file, read.Range.Start.Line, read.Range.Start.Column)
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
