// Copyright 2023 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package config

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/rs/zerolog/log"
	"github.com/zclconf/go-cty/cty"

	hhcl "github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclparse"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/terramate"
	"github.com/terramate-io/terramate/config/filter"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/fs"
	"github.com/terramate-io/terramate/hcl"
	"github.com/terramate-io/terramate/hcl/ast"
	"github.com/terramate-io/terramate/hcl/info"
	"github.com/terramate-io/terramate/printer"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/tg"
)

const (
	// ErrSchema indicates that the configuration has an invalid schema.
	ErrSchema errors.Kind = "config has an invalid schema"

	// ErrTerragruntEnv indicates that the Terragrunt module of a stack is
	// not known in the environment that Terramate runs Terragrunt with in
	// the stack. It is not known if the configuration of the stack is a
	// module there, or what it reads. The configuration can still load in
	// the environment of Terramate.
	ErrTerragruntEnv errors.Kind = "cannot load the Terragrunt module of a stack in its environment"
)

// Root is the root configuration tree.
// This type is just for ensure better type checking for the cases where a
// configuration for the root directory is expected and not from anywhere else.
type Root struct {
	// tree MUST never be nil
	tree *Tree

	// hasTerragruntStacks tells if the repository has any Terragrunt stack.
	hasTerragruntStacks *bool

	loadTerragruntModules bool

	maxTgWorkers int
	tgTaskChan   chan *Tree

	// The mutex and files below are needed until we figure a better way
	// of discovering Terragrunt modules.
	// The problem is that incomplete "terragrunt.hcl" files can exist
	// anywhere and only be used be referenced by includes (eg.: with find_in_parent_folders(), etc)
	// and then we have to accumulate the errors and the processed files until everything
	// is processed and then we ignore the error if the incomplete "terragrunt.hcl" was found
	// to be imported by actual root modules.
	tgmu             sync.RWMutex
	tgTransientErrs  map[string]error
	tgProcessedFiles map[string]struct{}

	runtime project.Runtime

	hclOpts []hcl.Option

	// tgEnv is the environment that Terramate runs Terragrunt with.
	tgEnv TerragruntEnv

	// goos is the operating system that the names of environment variables
	// are compared as.
	goos string
}

// TerragruntEnv is the environment that Terramate runs Terragrunt with in a
// stack, where it differs from the environment of Terramate.
type TerragruntEnv struct {
	// Vars returns the environment variables that terramate.config.run.env
	// sets for the stack.
	Vars func(st *Stack) (map[string]string, error)

	// Features returns the feature flags, as KEY=VALUE, that the command
	// line of Terragrunt sets for the stack. A command can differ by stack,
	// so it is only called for the modules where they can matter.
	Features func(st *Stack) ([]string, error)
}

// tgFeatureEnv is the environment variable of the feature flags of
// Terragrunt. A module that looks it up uses feature flags.
const tgFeatureEnv = "TG_FEATURE"

// SetTerragruntEnv sets the environment that Terramate runs Terragrunt with.
// It must be set before the Terragrunt modules are used.
func (root *Root) SetTerragruntEnv(env TerragruntEnv) {
	root.tgEnv = env
}

// Tree is the configuration tree.
// The tree maps the filesystem directories, which means each directory in the
// project has a tree instance even if it's empty (ie no .tm files in it).
type Tree struct {
	// Node is the configuration of this tree node.
	Node hcl.Config

	Skipped bool // tells if this node subdirs were skipped

	TerramateFiles []string
	OtherFiles     []string
	TmGenFiles     []string
	TgRootFile     string
	// Children is a map of configuration dir names to tree nodes.
	Children map[string]*Tree

	// This is loaded async when needTerragruntModulesLoaded is true.
	// Use tree.IsTerragruntModule() to check if this node is a Terragrunt module.
	// Use tree.TerragruntModule() to access it.
	terragruntModule             *tg.Module
	terragruntModuleLoadFinished chan struct{}

	// Parent is the parent node or nil if none.
	Parent *Tree

	// project root is only set if Parent == nil.
	root  *Root
	stack *Stack

	dir string

	// used for caching the loaded stack.
	muStacks sync.Mutex

	// tgWarned tells if the configuration was reported as an incomplete
	// root module when it was loaded.
	tgWarned bool

	// The Terragrunt module that TerragruntModule returns: the one in the
	// environment that Terramate runs Terragrunt with.
	tgModuleOnce sync.Once
	tgModule     *tg.Module
	tgModuleErr  error
}

// DirElem represents a node which is represented by a directory.
// Eg.: stack, config, etc.
type DirElem interface {
	Dir() project.Path
}

// List of directory based elements which implements the sorting interface
// by the directory path.
type List[T DirElem] []T

// TryLoadConfig try to load the Terramate configuration tree. It looks for the
// the config in fromdir and all parent directories until / is reached.
// If the configuration is found, it returns the whole configuration tree,
// configpath != "" and found as true.
func TryLoadConfig(fromdir string, loadTerragruntModules bool, hclOpts ...hcl.Option) (tree *Root, configpath string, found bool, err error) {
	for {
		parser, err := hcl.NewTerramateParser(fromdir, fromdir, hclOpts...)
		if err != nil {
			return nil, "", false, err
		}
		err = parser.AddDir(fromdir)
		if err != nil {
			return nil, "", false, err
		}
		ok, err := parser.IsRootConfig()
		if err != nil {
			return nil, "", false, err
		}

		if ok {
			cfg, err := parser.ParseConfig()
			if err != nil {
				return nil, fromdir, true, err
			}
			rootTree := NewTree(fromdir)
			rootTree.Node = *cfg
			root := NewRoot(rootTree, hclOpts...)
			root.loadTerragruntModules = loadTerragruntModules
			root.initTgWorkers()
			err = root.loadTree(rootTree, fromdir, hclOpts...)
			if err != nil {
				return nil, fromdir, true, err
			}
			close(root.tgTaskChan)
			root.initRuntime()
			return root, fromdir, true, nil
		}

		parent, ok := parentDir(fromdir)
		if !ok {
			break
		}
		fromdir = parent
	}
	return nil, "", false, nil
}

// NewRoot creates a new [Root] tree for the cfg tree.
func NewRoot(tree *Tree, hclOpts ...hcl.Option) *Root {
	r := &Root{
		hclOpts:      hclOpts,
		maxTgWorkers: runtime.NumCPU(),
		tgTaskChan:   make(chan *Tree, runtime.NumCPU()*3),
		goos:         runtime.GOOS,
	}
	tree.root = r
	r.tree = tree
	return r
}

func (root *Root) initTgWorkers() {
	if !root.loadTerragruntModules {
		return
	}
	tg.WarnConfigEnv()
	root.tgTransientErrs = map[string]error{}
	root.tgProcessedFiles = make(map[string]struct{})
	for i := 0; i < root.maxTgWorkers; i++ {
		go root.tgWorker()
	}
}

func (root *Root) tgWorker() {
	const trackTerragruntDependencies = false
	for tree := range root.tgTaskChan {
		tgFile := filepath.Join(tree.HostDir(), tree.TgRootFile)
		tgMod, isRootModule, err := tg.LoadModule(root.HostDir(), tree.Dir(), tree.TgRootFile, trackTerragruntDependencies)
		root.tgmu.Lock()
		if err != nil {
			root.tgTransientErrs[tgFile] = err
		} else if isRootModule {
			tree.terragruntModule = tgMod
			for file := range tgMod.FilesProcessed {
				root.tgProcessedFiles[file] = struct{}{}
			}
		} else if !tree.IsStack() || !tree.setsRunEnv(nil) {
			// The configuration of a stack can be a module in the
			// environment of its terramate.config.run.env: the warning
			// then waits until TerragruntModule loads it there.
			warnIncompleteRootModule(tgFile)
			tree.tgWarned = true
		}
		root.tgmu.Unlock()
		close(tree.terragruntModuleLoadFinished)
	}
}

// LoadRoot loads the root configuration tree.
func LoadRoot(rootdir string, loadTerragruntModules bool, hclOpts ...hcl.Option) (*Root, error) {
	rootcfg, err := hcl.ParseDir(rootdir, rootdir, hclOpts...)
	if err != nil {
		return nil, err
	}
	rootTree := NewTree(rootdir)
	rootTree.Node = *rootcfg
	root := NewRoot(rootTree, hclOpts...)
	root.loadTerragruntModules = loadTerragruntModules
	root.initTgWorkers()
	err = root.loadTree(rootTree, rootdir, hclOpts...)
	if err != nil {
		return nil, err
	}
	close(root.tgTaskChan)
	root.initRuntime()

	return root, nil
}

// Tree returns the root configuration tree.
func (root *Root) Tree() *Tree { return root.tree }

// HostDir returns the root directory.
func (root *Root) HostDir() string { return root.tree.RootDir() }

// HCLOptions returns the HCL options used to load the configuration.
func (root *Root) HCLOptions() []hcl.Option {
	return root.hclOpts
}

// Lookup a node from the root using a filesystem query path.
func (root *Root) Lookup(path project.Path) (node *Tree, found bool) {
	node, _, found = root.tree.lookup(path)
	return node, found
}

// Lookup2 is like Lookup but returns skipped as true if the path is not found because
// a parent directory was skipped.
func (root *Root) Lookup2(path project.Path) (node *Tree, skipped bool, found bool) {
	return root.tree.lookup(path)
}

// StacksByPaths returns the stacks from the provided relative paths.
func (root *Root) StacksByPaths(base project.Path, relpaths ...string) List[*Tree] {
	logger := log.With().
		Str("action", "root.StacksByPath").
		Stringer("basedir", base).
		Strs("paths", relpaths).
		Logger()

	normalizePaths := func(paths []string) []project.Path {
		pathmap := map[string]struct{}{}
		var normalized []project.Path
		for _, p := range paths {
			var pathstr string
			if path.IsAbs(p) {
				pathstr = p
			} else {
				pathstr = path.Join(base.String(), p)
			}
			if _, ok := pathmap[pathstr]; !ok {
				pathmap[pathstr] = struct{}{}
				normalized = append(normalized, project.NewPath(pathstr))
			}
		}
		return normalized
	}

	var stacks List[*Tree]
	for _, path := range normalizePaths(relpaths) {
		node, ok := root.Lookup(path)
		if !ok {
			logger.Warn().Msgf("path %s not found in configuration", path.String())
			continue
		}
		stacks = append(stacks, node.visit((*Tree).IsStack)...)
	}

	sort.Sort(stacks)

	return stacks
}

// StacksByTagsFilters returns the paths of all stacks matching the filters.
func (root *Root) StacksByTagsFilters(filters []string) (project.Paths, error) {
	clauses, hasFilter, err := filter.ParseTagClauses(filters...)
	if err != nil {
		return nil, err
	}
	return root.tree.visit(func(tree *Tree) bool {
		if !hasFilter || !tree.IsStack() {
			return false
		}
		return filter.MatchTags(clauses, tree.Node.Stack.Tags)
	}).Paths(), nil
}

// StackByID returns the stack with the given ID.
func (root *Root) StackByID(id string) (*Stack, bool, error) {
	stacks := root.tree.visit(func(tree *Tree) bool {
		return tree.IsStack() && tree.Node.Stack.ID == id
	})
	if len(stacks) == 0 {
		return nil, false, nil
	}
	if len(stacks) > 1 {
		printer.Stderr.Warnf("multiple stacks with the same ID %q found.", id)
	}
	stack, err := stacks[0].Stack()
	if err != nil {
		return nil, true, err
	}
	return stack, true, nil
}

// LoadSubTree loads a subtree located at cfgdir into the current tree.
func (root *Root) LoadSubTree(cfgdir project.Path) error {
	var parent project.Path

	var parentNode *Tree
	parent = cfgdir.Dir()
	for parent.String() != "/" {
		var found bool
		parentNode, found = root.Lookup(parent)
		if found {
			break
		}
		parent = parent.Dir()
	}

	if parentNode == nil {
		parentNode = root.Tree()
	}

	rootdir := root.HostDir()

	relpath := strings.TrimPrefix(cfgdir.String(), parent.String())
	relpath = strings.TrimPrefix(relpath, "/")
	components := strings.Split(relpath, "/")
	nextComponent := components[0]
	subtreeDir := filepath.Join(rootdir, parent.String(), nextComponent)

	err := root.loadTree(parentNode, subtreeDir, root.hclOpts...)
	if err != nil {
		return errors.E(err, "failed to load config from %s", subtreeDir)
	}

	if subtreeDir == rootdir {
		// root configuration reloaded
		*root = *NewRoot(root.Tree(), root.hclOpts...)
		root.initRuntime()
	}
	return nil
}

// Stacks return the stacks paths.
func (root *Root) Stacks() project.Paths {
	return root.tree.Stacks().Paths()
}

// Runtime returns a copy the runtime for the root terramate namespace as a
// cty.Value map.
func (root *Root) Runtime() project.Runtime {
	runtime := project.Runtime{}
	for k, v := range root.runtime {
		runtime[k] = v
	}
	return runtime
}

func (root *Root) initRuntime() {
	rootfs := cty.ObjectVal(map[string]cty.Value{
		"absolute": cty.StringVal(root.HostDir()),
		"basename": cty.StringVal(filepath.ToSlash(filepath.Base(root.HostDir()))),
	})
	rootpath := cty.ObjectVal(map[string]cty.Value{
		"fs": rootfs,
	})
	rootNS := cty.ObjectVal(map[string]cty.Value{
		"path": rootpath,
	})
	stacksNs := cty.ObjectVal(map[string]cty.Value{
		"list": toCtyStringList(root.Stacks().Strings()),
	})
	root.runtime = project.Runtime{
		"root":    rootNS,
		"stacks":  stacksNs,
		"version": cty.StringVal(terramate.Version()),
	}
}

// HostDir is the node absolute directory in the host.
func (tree *Tree) HostDir() string {
	return tree.dir
}

// Dir returns the directory as a project dir.
func (tree *Tree) Dir() project.Path {
	return project.PrjAbsPath(tree.RootDir(), tree.dir)
}

// RootDir returns the tree root directory..
func (tree *Tree) RootDir() string {
	if tree.Parent != nil {
		return tree.Parent.RootDir()
	}
	return tree.dir
}

// Root returns the root of the configuration tree.
func (tree *Tree) Root() *Root {
	if tree.Parent != nil {
		return tree.Parent.Root()
	}
	return tree.root
}

// RootTree returns the tree at the project root.
func (tree *Tree) RootTree() *Tree {
	if tree.Parent != nil {
		return tree.Parent.RootTree()
	}
	return tree
}

// SharingBackend returns the backend with given name.
func (tree *Tree) SharingBackend(name string) (hcl.SharingBackend, bool) {
	for _, backend := range tree.Node.SharingBackends {
		if backend.Name == name {
			return backend, true
		}
	}
	if tree.Parent != nil {
		return tree.Parent.SharingBackend(name)
	}
	return hcl.SharingBackend{}, false
}

// IsStack tells if the node is a stack.
func (tree *Tree) IsStack() bool {
	return tree.Node.Stack != nil
}

// IsInsideStack tells if current tree node is inside a parent stack.
func (tree *Tree) IsInsideStack() bool {
	if tree.Parent == nil {
		return false
	}
	if tree.Parent.IsStack() {
		return true
	}
	return tree.Parent.IsInsideStack()
}

// Stack returns the stack object.
func (tree *Tree) Stack() (*Stack, error) {
	tree.muStacks.Lock()
	defer tree.muStacks.Unlock()
	if tree.stack == nil {
		s, err := LoadStack(tree.Root(), tree.Dir())
		if err != nil {
			return nil, err
		}
		tree.stack = s
	}
	return tree.stack, nil
}

// Stacks returns the stack nodes from the tree.
// The search algorithm is a Deep-First-Search (DFS).
func (tree *Tree) Stacks() List[*Tree] {
	stacks := tree.visit((*Tree).IsStack)
	sort.Sort(stacks)
	return stacks
}

// warnIncompleteRootModule warns that the Terragrunt configuration file
// tgFile is not a module.
func warnIncompleteRootModule(tgFile string) {
	printer.Stderr.Warnf("Terragrunt file %q is an incomplete root module. If this is only meant to be included by actual root modules, consider renaming it and adjust the configuration accordingly (e.g. \"terragrunt-root.hcl\").", tgFile)
}

// envNameKey returns the key that the name of an environment variable is
// compared by on the operating system goos. Names are case-insensitive on
// Windows.
func envNameKey(goos, name string) string {
	if goos == "windows" {
		return strings.ToUpper(name)
	}
	return name
}

// setsTerragruntConfigFile tells if the environment variable name sets the
// Terragrunt configuration file on the operating system goos, where the
// names of the variables are compared as envNameKey gives them.
func setsTerragruntConfigFile(goos, name string) bool {
	return tg.SetsConfigFile(envNameKey(goos, name))
}

// envNameKeys returns the keys of the names of environment variables, as
// envNameKey gives them.
func envNameKeys(goos string, names []string) map[string]struct{} {
	keys := make(map[string]struct{}, len(names))
	for _, name := range names {
		keys[envNameKey(goos, name)] = struct{}{}
	}
	return keys
}

// setsRunEnv tells if terramate.config.run.env sets an environment variable
// for the node, as an attribute of the node or of a parent. With names, only
// the variables whose keys, as envNameKey gives them, are in names count.
func (tree *Tree) setsRunEnv(names map[string]struct{}) bool {
	goos := tree.Root().goos
	for node := tree; node != nil; node = node.Parent {
		if !node.Node.HasRunEnv() {
			continue
		}
		for name := range node.Node.Terramate.Config.Run.Env.Attributes {
			if names == nil {
				return true
			}
			if _, ok := names[envNameKey(goos, name)]; ok {
				return true
			}
		}
	}
	return false
}

// runEnvDiffers tells if a variable of vars has another value than in the
// environment of Terramate, that lookupEnv returns. Only the variables whose
// keys, as envNameKey gives them, are in lookups count, or all of them with
// all.
func runEnvDiffers(goos string, vars map[string]string, lookups map[string]struct{}, all bool, lookupEnv func(string) (string, bool)) bool {
	for name, val := range vars {
		if _, lookedUp := lookups[envNameKey(goos, name)]; !lookedUp && !all {
			continue
		}
		if current, ok := lookupEnv(name); !ok || current != val {
			return true
		}
	}
	return false
}

// resolveTerragruntModule sets the module that TerragruntModule returns.
func (tree *Tree) resolveTerragruntModule() {
	partOfModule := false
	var ferr error
	if mod := tree.terragruntModule; mod != nil {
		tree.tgModule = mod
	} else {
		// The configuration failed to load, or it is not a module. An
		// error is ignored if another module includes the file: it is a
		// part of that module and not a module of its own, unless the
		// environment of its stack makes it one.
		tgFile := filepath.Join(tree.HostDir(), tree.TgRootFile)
		root := tree.Root()
		root.tgmu.Lock()
		var failed bool
		ferr, failed = root.tgTransientErrs[tgFile]
		_, included := root.tgProcessedFiles[tgFile]
		if failed && included {
			delete(root.tgTransientErrs, tgFile)
		}
		root.tgmu.Unlock()
		partOfModule = failed && included
		if !partOfModule {
			tree.tgModuleErr = ferr
		}
	}

	tree.loadTerragruntModuleInEnv()

	if ferr != nil && !partOfModule && tree.tgModule == nil && errors.IsKind(tree.tgModuleErr, ErrTerragruntEnv) {
		// The configuration fails in the environment of Terramate, and the
		// environment of its stack cannot be evaluated. The load error is
		// what explains the stack, as before Terramate read run.env.
		tree.tgModuleErr = ferr
	}

	if ferr == nil && tree.tgModuleErr != nil && !errors.IsKind(tree.tgModuleErr, ErrTerragruntEnv) {
		// The configuration loads in the environment of Terramate, but it
		// fails in the environment of its stack: it is not known if it is
		// a module there, or what it reads.
		tree.tgModuleErr = errors.E(ErrTerragruntEnv, tree.tgModuleErr,
			"stack %s: the configuration fails in its environment, unlike in the environment of Terramate", tree.Dir())
	}

	if partOfModule && tree.tgModule == nil {
		// It is not a module in the environment of its stack either, or
		// it fails there as it fails in the environment of Terramate: it
		// is still only a part of the module that includes it. If it fails
		// in another way, it is not known if it is a module there.
		if err := tree.tgModuleErr; err != nil && err.Error() != ferr.Error() {
			if !errors.IsKind(err, ErrTerragruntEnv) {
				err = errors.E(ErrTerragruntEnv, err,
					"stack %s: the configuration fails in its environment, unlike in the environment of Terramate", tree.Dir())
			}
			tree.tgModuleErr = err
			return
		}
		tree.tgModuleErr = nil
		return
	}
	if tree.tgModule == nil && tree.tgModuleErr == nil && !tree.tgWarned {
		warnIncompleteRootModule(filepath.Join(tree.HostDir(), tree.TgRootFile))
	}
}

// loadTerragruntModuleInEnv loads the Terragrunt configuration of the stack
// again, in the environment that Terramate runs Terragrunt with, if it can
// differ there:
//
//   - The module looks up an environment variable that the
//     terramate.config.run.env of the stack sets to another value, or it
//     looks up the feature flags and the command line sets them.
//   - The module runs commands, and run.env sets a variable for the stack
//     to another value. What a command reads is not known.
//   - The configuration failed to load or is not a module, and run.env sets
//     a variable for the stack or the command line sets feature flags. What
//     the configuration looks up is not known then.
//
// The configuration is then loaded with all the variables of run.env and with
// the feature flags of the command line, as the values that it looks up can
// make it look up others. The environment of a stack is not evaluated if
// run.env sets no variable that the module looks up, and the feature flags of
// the command line only if the module looks them up or is loaded again.
func (tree *Tree) loadTerragruntModuleInEnv() {
	if !tree.IsStack() {
		return
	}
	root := tree.Root()
	setsVars := root.tgEnv.Vars != nil && tree.setsRunEnv(nil)
	mod := tree.terragruntModule

	fail := func(err error) {
		tree.tgModule, tree.tgModuleErr = nil, err
	}
	var features []string
	featuresDone := false
	loadFeatures := func() error {
		if featuresDone || root.tgEnv.Features == nil {
			return nil
		}
		featuresDone = true
		st, err := tree.Stack()
		if err != nil {
			return errors.E(ErrTerragruntEnv, err, "loading stack %s", tree.Dir())
		}
		features, err = root.tgEnv.Features(st)
		if err != nil {
			return errors.E(ErrTerragruntEnv, err, "evaluating the feature flags of Terragrunt in stack %s", tree.Dir())
		}
		return nil
	}

	var lookups map[string]struct{}
	differs := false
	if mod == nil {
		if err := loadFeatures(); err != nil {
			fail(err)
			return
		}
		if !setsVars && len(features) == 0 {
			return
		}
		differs = true
	} else {
		if len(mod.Env) == 0 && !mod.RunsCommands {
			return
		}
		lookups = envNameKeys(root.goos, mod.Env)
		if _, usesFeatures := lookups[envNameKey(root.goos, tgFeatureEnv)]; usesFeatures {
			if err := loadFeatures(); err != nil {
				fail(err)
				return
			}
			differs = len(features) > 0
		}
		// The variables that a command reads are not known: any variable
		// of run.env can change its output.
		readsRunEnv := setsVars && (mod.RunsCommands || tree.setsRunEnv(lookups))
		if !differs && !readsRunEnv {
			return
		}
	}

	var env tg.Env
	if setsVars {
		st, err := tree.Stack()
		if err != nil {
			fail(errors.E(ErrTerragruntEnv, err, "loading stack %s", tree.Dir()))
			return
		}
		vars, err := root.tgEnv.Vars(st)
		if err != nil {
			fail(errors.E(ErrTerragruntEnv, err, "loading the environment of Terragrunt in stack %s", tree.Dir()))
			return
		}
		env.Vars = vars
		if runEnvDiffers(root.goos, vars, lookups, mod != nil && mod.RunsCommands, os.LookupEnv) {
			differs = true
		}
	}
	if !differs {
		// The module looks up the same values in both environments.
		return
	}
	if err := loadFeatures(); err != nil {
		fail(err)
		return
	}
	env.Features = features

	envMod, _, err := tg.LoadModuleWithEnv(root.HostDir(), tree.Dir(), tree.TgRootFile, false, env)
	tree.tgModule, tree.tgModuleErr = envMod, err
}

// IsTerragruntModule tells if the node is a Terragrunt module.
func (tree *Tree) IsTerragruntModule() bool {
	return tree.TgRootFile != ""
}

// TerragruntStackFile is the name of the file that configures a Terragrunt
// stack. Terramate does not read it yet.
const TerragruntStackFile = "terragrunt.stack.hcl"

// HasTerragruntStackFile tells if the directory of the node has a Terragrunt
// stack file.
func (tree *Tree) HasTerragruntStackFile() bool {
	return slices.Contains(tree.OtherFiles, TerragruntStackFile)
}

// TerragruntModule returns the Terragrunt module for this node, in the
// environment that Terramate runs Terragrunt with in the stack of the node.
// It returns nil and no error if the configuration is not a module.
func (tree *Tree) TerragruntModule() (*tg.Module, error) {
	if !tree.IsTerragruntModule() {
		return nil, errors.E(errors.ErrInternal, "node is not a Terragrunt module")
	}
	<-tree.terragruntModuleLoadFinished
	tree.tgModuleOnce.Do(tree.resolveTerragruntModule)
	return tree.tgModule, tree.tgModuleErr
}

func (tree *Tree) visit(cond func(*Tree) bool) List[*Tree] {
	var r List[*Tree]
	if cond(tree) {
		r = append(r, tree)
	}
	for name, child := range tree.Children {
		if !Skip(name) {
			r = append(r, child.visit(cond)...)
		}
	}
	return r
}

// Lookup a node from the tree using a filesystem query path.
// The abspath is relative to the current tree node.
func (tree *Tree) lookup(abspath project.Path) (node *Tree, skipped bool, found bool) {
	if tree.Skipped {
		return nil, true, false
	}
	pathstr := abspath.String()
	if len(pathstr) == 0 || pathstr[0] != '/' {
		return nil, false, false
	}

	parts := strings.Split(pathstr, "/")
	cfg := tree
	parts = parts[1:] // skip root/current cfg
	for i := 0; i < len(parts); i++ {
		if parts[i] == "" {
			continue
		}
		node, found := cfg.Children[parts[i]]
		if !found {
			return nil, cfg.Skipped, false
		}
		cfg = node
	}
	return cfg, false, true
}

// AsList returns a list with this node and all its children.
func (tree *Tree) AsList() List[*Tree] {
	result := List[*Tree]{
		tree,
	}

	for _, children := range tree.Children {
		result = append(result, children.AsList()...)
	}
	return result
}

func (l List[T]) Len() int           { return len(l) }
func (l List[T]) Less(i, j int) bool { return l[i].Dir().String() < l[j].Dir().String() }
func (l List[T]) Swap(i, j int)      { l[i], l[j] = l[j], l[i] }

func (root *Root) loadTree(parentTree *Tree, cfgdir string, hclOpts ...hcl.Option) error {
	logger := log.With().
		Str("action", "config.loadTree()").
		Str("rootdir", root.HostDir()).
		Str("dir", cfgdir).
		Logger()

	filesResult, err := fs.ListTerramateFiles(cfgdir)
	if err != nil {
		return err
	}

	for _, fname := range filesResult.Skipped {
		if fname == terramate.SkipFilename {
			logger.Debug().Msg("skip file found: skipping whole subtree")
			tree := newSkippedTree(cfgdir)
			tree.Parent = parentTree
			parentTree.Children[filepath.Base(cfgdir)] = tree
			return nil
		}
	}

	rootdir := root.HostDir()
	rootOpts := append([]hcl.Option{hcl.WithExperiments(root.tree.Node.Experiments()...)}, hclOpts...)

	if cfgdir != rootdir {
		tree := NewTree(cfgdir)

		p, err := hcl.NewTerramateParser(
			rootdir,
			cfgdir,
			rootOpts...,
		)
		if err != nil {
			return err
		}
		for _, filename := range filesResult.TmFiles {
			path := filepath.Join(cfgdir, filename)

			data, err := os.ReadFile(path)
			if err != nil {
				return errors.E(err, "reading config file %q", path)
			}

			if err := p.AddFileContent(path, data); err != nil {
				return err
			}
		}
		cfg, err := p.ParseConfig()
		if err != nil {
			return err
		}

		if cfg.IsRootConfig() {
			printer.Stderr.Warnf("root config found outside root dir: %s", cfgdir)
		}

		tree.Node = *cfg
		tree.TerramateFiles = filesResult.TmFiles
		tree.OtherFiles = filesResult.OtherFiles
		tree.TmGenFiles = filesResult.TmGenFiles
		tree.TgRootFile = filesResult.TgRootFile
		tree.Parent = parentTree
		parentTree.Children[filepath.Base(cfgdir)] = tree

		parentTree = tree
	} else {
		parentTree.TerramateFiles = filesResult.TmFiles
		parentTree.OtherFiles = filesResult.OtherFiles
		parentTree.TmGenFiles = filesResult.TmGenFiles
		parentTree.TgRootFile = filesResult.TgRootFile
	}

	if root.loadTerragruntModules && parentTree.Node.HasRunEnv() {
		for name := range parentTree.Node.Terramate.Config.Run.Env.Attributes {
			if setsTerragruntConfigFile(root.goos, name) {
				tg.WarnOtherConfigFile(fmt.Sprintf("The variable %s of terramate.config.run.env in %s", name, parentTree.Dir()))
			}
		}
	}
	if filesResult.TgUnreadRootFile != "" && root.loadTerragruntModules {
		tg.WarnUnreadRootFile(cfgdir, filesResult.TgRootFile, filesResult.TgUnreadRootFile)
	}
	if filesResult.TgRootFile != "" && root.loadTerragruntModules {
		parentTree.terragruntModuleLoadFinished = make(chan struct{})
		root.tgTaskChan <- parentTree
	}

	err = processTmGenFiles(root, parentTree, cfgdir, filesResult.TmGenFiles)
	if err != nil {
		return err
	}

	for _, fname := range filesResult.Dirs {
		if Skip(fname) {
			continue
		}

		dir := filepath.Join(cfgdir, fname)
		err = root.loadTree(parentTree, dir, rootOpts...)
		if err != nil {
			return errors.E(err, "loading from %s", dir)
		}
	}
	return nil
}

func processTmGenFiles(root *Root, parentTree *Tree, cfgdir string, files []string) error {
	const tmgenSuffix = ".tmgen"

	tmgenEnabled := root.HasExperiment("tmgen")

	// process all .tmgen files.
	for _, fname := range files {
		absFname := filepath.Join(cfgdir, fname)

		if !tmgenEnabled {
			printer.Stderr.Warn(
				fmt.Sprintf("found %q but `tmgen` is not enabled in the `terramate.config.experiments` attribute",
					absFname,
				),
			)
			continue
		}

		content, err := os.ReadFile(absFname)
		if err != nil {
			return errors.E(err, "failed to read .tmgen file")
		}
		parser := hclparse.NewParser()
		hclFile, diags := parser.ParseHCL(content, fname)
		if diags.HasErrors() {
			return errors.E(diags, "failed to parse .tmgen file")
		}

		lines := bytes.Split(content, []byte{'\n'})
		nLines := len(lines)
		lastLineNColumns := len(lines[nLines-1])

		label := fname[:len(fname)-len(tmgenSuffix)] // removes suffix

		body, ok := hclFile.Body.(*hclsyntax.Body)
		if !ok {
			panic(errors.E(errors.ErrInternal, "unexpected parsed HCL body"))
		}

		block := &hhcl.Block{
			Type: "content",
			Body: body,
		}

		// should never fail
		inheritFalse, diags := hclsyntax.ParseExpression([]byte("false"), "<implicit block>", hhcl.InitialPos)
		if diags.HasErrors() {
			panic(errors.E(errors.ErrInternal, diags))
		}

		inheritAttr := &hclsyntax.Attribute{
			Name: "inherit",
			Expr: inheritFalse,
		}

		implicitGenBlock := hcl.GenHCLBlock{
			IsImplicitBlock: true,
			Dir:             project.PrjAbsPath(root.HostDir(), cfgdir),
			Inherit:         inheritAttr,
			Range: info.NewRange(root.HostDir(), hhcl.Range{
				Filename: absFname,
				Start:    hhcl.InitialPos,
				End: hhcl.Pos{
					Line:   nLines,
					Column: lastLineNColumns,
					Byte:   len(content) - 1,
				},
			}),
			Label:   label,
			Lets:    ast.NewMergedBlock("lets", []string{}),
			Asserts: nil,
			Content: block,
		}

		parentTree.Node.Generate.HCLs = append(parentTree.Node.Generate.HCLs, implicitGenBlock)
	}
	return nil
}

// IsEmptyConfig tells if the configuration is empty.
func (tree *Tree) IsEmptyConfig() bool {
	return tree.Node.IsEmpty()
}

// NonEmptyGlobalsParent returns a parent configuration which has globals defined, if any.
func (tree *Tree) NonEmptyGlobalsParent() *Tree {
	parent := tree.Parent
	for parent != nil && !parent.Node.HasGlobals() {
		parent = parent.Parent
	}
	return parent
}

// IsStack returns true if the given directory is a stack, false otherwise.
func IsStack(root *Root, dir string) bool {
	node, ok := root.Lookup(project.PrjAbsPath(root.HostDir(), dir))
	return ok && node.IsStack()
}

// NewTree creates a new tree node.
func NewTree(cfgdir string) *Tree {
	return &Tree{
		dir:      cfgdir,
		Children: make(map[string]*Tree),
	}
}

func newSkippedTree(cfgdir string) *Tree {
	t := NewTree(cfgdir)
	t.Skipped = true
	return t
}

func (tree *Tree) hasExperiment(name string) bool {
	if tree.Parent != nil {
		return tree.Parent.hasExperiment(name)
	}
	if tree.Node.Terramate == nil || tree.Node.Terramate.Config == nil {
		return false
	}

	return slices.Contains(tree.Node.Terramate.Config.Experiments, name)
}

// HasExperiment returns true if the given experiment name is set.
func (root *Root) HasExperiment(name string) bool {
	return root.tree.hasExperiment(name)
}

// TerragruntEnabledOption returns the configured `terramate.config.change_detection.terragrunt.enabled` option.
func (root *Root) TerragruntEnabledOption() hcl.TerragruntChangeDetectionEnabledOption {
	if root.tree.Node.Terramate != nil &&
		root.tree.Node.Terramate.Config != nil &&
		root.tree.Node.Terramate.Config.ChangeDetection != nil &&
		root.tree.Node.Terramate.Config.ChangeDetection.Terragrunt != nil {
		return root.tree.Node.Terramate.Config.ChangeDetection.Terragrunt.Enabled
	}
	return hcl.TerragruntAutoOption // "auto" is the default.
}

// ChangeDetectionGitConfig returns the `terramate.config.change_detection.git` object config.
func (root *Root) ChangeDetectionGitConfig() (*hcl.GitChangeDetectionConfig, bool) {
	if root.tree.Node.Terramate != nil &&
		root.tree.Node.Terramate.Config != nil &&
		root.tree.Node.Terramate.Config.ChangeDetection != nil &&
		root.tree.Node.Terramate.Config.ChangeDetection.Git != nil {
		return root.tree.Node.Terramate.Config.ChangeDetection.Git, true
	}
	return nil, false
}

// HasTerragruntStacks returns true if the stack loading has detected Terragrunt files.
func (root *Root) HasTerragruntStacks() bool {
	b := root.hasTerragruntStacks
	if b == nil {
		panic(errors.E(errors.ErrInternal, "root.HasTerragruntStacks should be called after stacks list is computed"))
	}
	return *b
}

// IsTerragruntChangeDetectionEnabled returns true if Terragrunt change detection integration
// must be executed.
func (root *Root) IsTerragruntChangeDetectionEnabled() (ret bool) {
	switch opt := root.TerragruntEnabledOption(); opt {
	case hcl.TerragruntOffOption:
		return false
	case hcl.TerragruntForceOption:
		return true
	case hcl.TerragruntAutoOption:
		return root.HasTerragruntStacks()
	default:
		panic(errors.E(errors.ErrInternal, "unexpected terragrunt option: %v", opt))
	}
}

// IsTargetsEnabled returns the configured `terramate.config.cloud.targets.enabled` option.
func (root *Root) IsTargetsEnabled() bool {
	if root.tree.Node.Terramate != nil &&
		root.tree.Node.Terramate.Config != nil &&
		root.tree.Node.Terramate.Config.Cloud != nil &&
		root.tree.Node.Terramate.Config.Cloud.Targets != nil {
		return root.tree.Node.Terramate.Config.Cloud.Targets.Enabled
	}
	return false
}

// Skip returns true if the given file/dir name should be ignored by Terramate.
func Skip(name string) bool {
	// assumes filename length > 0
	return name[0] == '.'
}

func parentDir(dir string) (string, bool) {
	parent := filepath.Dir(dir)
	return parent, parent != dir
}

func toCtyStringList(list []string) cty.Value {
	if len(list) == 0 {
		// cty panics if the list is empty
		return cty.ListValEmpty(cty.String)
	}
	res := make([]cty.Value, len(list))
	for i, elem := range list {
		res[i] = cty.StringVal(elem)
	}
	return cty.ListVal(res)
}
