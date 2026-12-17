// Copyright 2023 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package config

import (
	"bytes"
	"fmt"
	"maps"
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
)

// Root is the root configuration tree.
// This type is just for ensure better type checking for the cases where a
// configuration for the root directory is expected and not from anywhere else.
type Root struct {
	// tree MUST never be nil
	tree *Tree

	// hasTerragruntStacks tells if the repository has any Terragrunt stack.
	hasTerragruntStacks *bool

	maxTgWorkers int

	// tgTrees are the nodes of the Terragrunt configurations, which
	// tgLoadOnce loads, all at once, when a module is first needed.
	tgTrees    []*Tree
	tgLoadOnce sync.Once

	// tgWarnings warn about Terragrunt configurations that Terramate does
	// not read. WarnTerragruntConfigFiles prints them.
	tgWarnings []func()

	// The mutex and files below are needed until we figure a better way
	// of discovering Terragrunt modules.
	// The problem is that incomplete "terragrunt.hcl" files can exist
	// anywhere and only be used be referenced by includes (eg.: with find_in_parent_folders(), etc)
	// and then we have to accumulate the errors and the processed files until everything
	// is processed and then we ignore the error if the incomplete "terragrunt.hcl" was found
	// to be imported by actual root modules.
	tgmu             sync.RWMutex
	tgTransientErrs  map[string]error
	tgProcessedFiles map[string][]*Tree

	runtime project.Runtime

	hclOpts []hcl.Option

	// tgEnv is the environment that Terramate runs Terragrunt with.
	tgEnv TerragruntEnv

	// goos is the operating system that the names of environment variables
	// are compared as.
	goos string
}

// TerragruntEnv is the environment that Terramate runs Terragrunt with in a
// stack, where it differs from the environment of Terramate. The module of a
// stack is loaded once, in that environment, and the functions are only
// called when the load reads what they return.
type TerragruntEnv struct {
	// Vars returns the environment variables that terramate.config.run.env
	// sets for the stack. It is called at most once per stack, when
	// Terragrunt looks up a variable that run.env sets, or runs a command.
	Vars func(st *Stack) (map[string]string, error)

	// Features returns the feature flags, as KEY=VALUE, that the command
	// line of Terragrunt sets for the stack. A command can differ by stack,
	// so it is only called for the modules that evaluate feature flags.
	Features func(st *Stack) ([]string, error)
}

// ErrTerragruntEnv is the kind of error of an environment of Terragrunt that
// cannot be evaluated.
const ErrTerragruntEnv errors.Kind = "evaluating the environment of Terragrunt"

// SetTerragruntEnv sets the environment that Terramate runs Terragrunt with.
// It must be set before the Terragrunt modules are used: they are loaded
// when TerragruntModule is first called.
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

	// This is loaded when a module is first needed, if the root loads
	// Terragrunt modules. Use tree.IsTerragruntModule() to check if this
	// node is a Terragrunt module. Use tree.TerragruntModule() to access it.
	terragruntModule *tg.Module

	// Parent is the parent node or nil if none.
	Parent *Tree

	// project root is only set if Parent == nil.
	root  *Root
	stack *Stack

	dir string

	// used for caching the loaded stack.
	muStacks sync.Mutex

	// The Terragrunt module that TerragruntModule returns.
	tgModuleOnce sync.Once
	tgModule     *tg.Module
	tgModuleErr  error

	// tgEnv is the environment that the Terragrunt configuration of the
	// node is loaded in, and tgEnvUses what the load looked up there.
	tgEnv     tg.Env
	tgEnvUses tgEnvUses
}

// tgEnvUses records what a load of a Terragrunt configuration looks up in
// its environment.
type tgEnvUses struct {
	mu       sync.Mutex
	names    map[string]struct{}
	vars     bool
	features bool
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
func TryLoadConfig(fromdir string, hclOpts ...hcl.Option) (tree *Root, configpath string, found bool, err error) {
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
			err = root.loadTree(rootTree, fromdir, hclOpts...)
			if err != nil {
				return nil, fromdir, true, err
			}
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
		goos:         runtime.GOOS,
	}
	tree.root = r
	r.tree = tree
	return r
}

// loadAllTerragruntModules loads the Terragrunt configurations of the
// project, in parallel, each once, in the environment that Terramate runs
// Terragrunt with in its node. All are loaded before any is resolved, since
// an error of a configuration is ignored if it is a part of another module.
func (root *Root) loadAllTerragruntModules() {
	root.tgTransientErrs = map[string]error{}
	root.tgProcessedFiles = map[string][]*Tree{}
	tasks := make(chan *Tree)
	var wg sync.WaitGroup
	for i := 0; i < root.maxTgWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tree := range tasks {
				tree.loadTerragruntModule()
			}
		}()
	}
	for _, tree := range root.tgTrees {
		tasks <- tree
	}
	close(tasks)
	wg.Wait()
}

// loadTerragruntModule loads the Terragrunt configuration of the node, in
// the environment that Terramate runs Terragrunt with there.
func (tree *Tree) loadTerragruntModule() {
	const trackTerragruntDependencies = false
	root := tree.Root()
	tgFile := filepath.Join(tree.HostDir(), tree.TgRootFile)
	tree.tgEnv = tree.terragruntEnv()
	tgMod, isRootModule, err := tg.LoadModuleWithEnv(root.HostDir(), tree.Dir(), tree.TgRootFile,
		trackTerragruntDependencies, tree.recordEnvUses(tree.tgEnv))
	root.tgmu.Lock()
	defer root.tgmu.Unlock()
	switch {
	case err != nil:
		root.tgTransientErrs[tgFile] = err
	case isRootModule:
		tree.terragruntModule = tgMod
		for file := range tgMod.FilesProcessed {
			root.tgProcessedFiles[file] = append(root.tgProcessedFiles[file], tree)
		}
	default:
		warnIncompleteRootModule(tgFile)
	}
}

// terragruntEnv returns the environment that Terramate runs Terragrunt with
// in the node: the environment of Terramate, and in a stack, the variables
// that its terramate.config.run.env sets and the feature flags of the
// command line. run.env is only evaluated, once, when Terragrunt looks up a
// variable that it sets, or runs a command.
func (tree *Tree) terragruntEnv() tg.Env {
	root := tree.Root()
	if !tree.IsStack() {
		return tg.Env{}
	}
	var env tg.Env
	if root.tgEnv.Vars != nil && tree.setsRunEnv(nil) {
		env = tg.NewEnv(
			func(name string) bool {
				return tree.setsRunEnv(envNameKeys(root.goos, []string{name}))
			},
			func() (map[string]string, error) {
				st, err := tree.Stack()
				if err != nil {
					return nil, errors.E(ErrTerragruntEnv, err, "loading stack %s", tree.Dir())
				}
				vars, err := root.tgEnv.Vars(st)
				if err != nil {
					return nil, errors.E(ErrTerragruntEnv, err,
						"evaluating terramate.config.run.env of stack %s for Terragrunt", tree.Dir())
				}
				return vars, nil
			},
		)
	}
	if root.tgEnv.Features != nil {
		env.Features = sync.OnceValues(func() ([]string, error) {
			st, err := tree.Stack()
			if err != nil {
				return nil, errors.E(ErrTerragruntEnv, err, "loading stack %s", tree.Dir())
			}
			features, err := root.tgEnv.Features(st)
			if err != nil {
				return nil, errors.E(ErrTerragruntEnv, err,
					"evaluating the feature flags of Terragrunt in stack %s", tree.Dir())
			}
			return features, nil
		})
	}
	return env
}

// recordEnvUses returns env, which records in the node the variables, the
// use of all of them by a command, and the feature flags that are looked up
// in it.
func (tree *Tree) recordEnvUses(env tg.Env) tg.Env {
	uses := &tree.tgEnvUses
	recorded := env
	recorded.LookupEnv = func(name string) (string, bool, error) {
		uses.mu.Lock()
		if uses.names == nil {
			uses.names = map[string]struct{}{}
		}
		uses.names[name] = struct{}{}
		uses.mu.Unlock()
		return lookupTerragruntEnv(env, name)
	}
	if env.Vars != nil {
		recorded.Vars = func() (map[string]string, error) {
			uses.mu.Lock()
			uses.vars = true
			uses.mu.Unlock()
			return env.Vars()
		}
	}
	if env.Features != nil {
		recorded.Features = func() ([]string, error) {
			uses.mu.Lock()
			uses.features = true
			uses.mu.Unlock()
			return env.Features()
		}
	}
	return recorded
}

// lookupTerragruntEnv returns the variable name of env, which is the one of
// Terramate if env sets no lookup.
func lookupTerragruntEnv(env tg.Env, name string) (string, bool, error) {
	if env.LookupEnv == nil {
		val, ok := os.LookupEnv(name)
		return val, ok, nil
	}
	return env.LookupEnv(name)
}

// sameTerragruntEnv tells if the Terragrunt configurations of the nodes are
// loaded in the same environment, as far as their loads look it up: each
// variable that one of them looks up has the same value in both, all the
// variables are the same if a command of one of them reads them, and the
// feature flags are the same if one of them uses them. A variable or feature
// flags that cannot be evaluated are not the same.
func (tree *Tree) sameTerragruntEnv(other *Tree) bool {
	names := map[string]struct{}{}
	vars, features := false, false
	for _, t := range []*Tree{tree, other} {
		t.tgEnvUses.mu.Lock()
		for name := range t.tgEnvUses.names {
			names[name] = struct{}{}
		}
		vars = vars || t.tgEnvUses.vars
		features = features || t.tgEnvUses.features
		t.tgEnvUses.mu.Unlock()
	}
	if vars && !sameTerragruntVars(tree.tgEnv, other.tgEnv) {
		return false
	}
	for name := range names {
		val, ok, err := lookupTerragruntEnv(tree.tgEnv, name)
		if err != nil {
			return false
		}
		otherVal, otherOK, err := lookupTerragruntEnv(other.tgEnv, name)
		if err != nil || val != otherVal || ok != otherOK {
			return false
		}
	}
	if !features {
		return true
	}
	flags := func(env tg.Env) ([]string, error) {
		if env.Features == nil {
			return nil, nil
		}
		return env.Features()
	}
	treeFlags, err := flags(tree.tgEnv)
	if err != nil {
		return false
	}
	otherFlags, err := flags(other.tgEnv)
	return err == nil && slices.Equal(treeFlags, otherFlags)
}

// sameTerragruntVars tells if the environments set the same variables in
// addition to the ones of Terramate, or instead of them. Variables that
// cannot be evaluated are not the same.
func sameTerragruntVars(env, other tg.Env) bool {
	vars := func(env tg.Env) (map[string]string, error) {
		if env.Vars == nil {
			return nil, nil
		}
		return env.Vars()
	}
	envVars, err := vars(env)
	if err != nil {
		return false
	}
	otherVars, err := vars(other)
	return err == nil && maps.Equal(envVars, otherVars)
}

// LoadRoot loads the root configuration tree.
func LoadRoot(rootdir string, hclOpts ...hcl.Option) (*Root, error) {
	rootcfg, err := hcl.ParseDir(rootdir, rootdir, hclOpts...)
	if err != nil {
		return nil, err
	}
	rootTree := NewTree(rootdir)
	rootTree.Node = *rootcfg
	root := NewRoot(rootTree, hclOpts...)
	err = root.loadTree(rootTree, rootdir, hclOpts...)
	if err != nil {
		return nil, err
	}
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

// resolveTerragruntModule sets the module that TerragruntModule returns.
func (tree *Tree) resolveTerragruntModule() {
	if mod := tree.terragruntModule; mod != nil {
		tree.tgModule = mod
		return
	}
	// The configuration failed to load, or it is not a module. An error is
	// ignored if another module includes the file, or reads it to load, in
	// the same environment: it is a part of that module and not a module of
	// its own. In another environment, the error can come from what differs,
	// so it is an error of the node. An environment that cannot be
	// evaluated is an error anyway.
	tgFile := filepath.Join(tree.HostDir(), tree.TgRootFile)
	root := tree.Root()
	root.tgmu.Lock()
	defer root.tgmu.Unlock()
	ferr, failed := root.tgTransientErrs[tgFile]
	if failed && !errors.IsKind(ferr, ErrTerragruntEnv) {
		for _, includer := range root.tgProcessedFiles[tgFile] {
			if tree.sameTerragruntEnv(includer) {
				delete(root.tgTransientErrs, tgFile)
				return
			}
		}
	}
	tree.tgModuleErr = ferr
}

// WarnTerragruntConfigFiles warns about the Terragrunt configurations that
// change detection and the dependency filters miss, since Terramate does not
// read them, unless Terragrunt change detection is off.
func (root *Root) WarnTerragruntConfigFiles() {
	if root.TerragruntEnabledOption() == hcl.TerragruntOffOption {
		return
	}
	tg.WarnConfigEnv()
	for _, warn := range root.tgWarnings {
		warn()
	}
}

// IsTerragruntModule tells if the node is a Terragrunt module.
func (tree *Tree) IsTerragruntModule() bool {
	return tree.TgRootFile != ""
}

// TerragruntModule returns the Terragrunt module for this node, in the
// environment that Terramate runs Terragrunt with in the stack of the node.
// It returns nil and no error if the configuration is not a module. The
// first call loads the modules of all nodes. It must only be called if
// [Root.IsTerragruntChangeDetectionEnabled] is true.
func (tree *Tree) TerragruntModule() (*tg.Module, error) {
	if !tree.IsTerragruntModule() {
		return nil, errors.E(errors.ErrInternal, "node is not a Terragrunt module")
	}
	root := tree.Root()
	if !root.IsTerragruntChangeDetectionEnabled() {
		return nil, errors.E(errors.ErrInternal, "Terragrunt change detection is disabled")
	}
	root.tgLoadOnce.Do(root.loadAllTerragruntModules)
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

	if parentTree.Node.HasRunEnv() {
		for name := range parentTree.Node.Terramate.Config.Run.Env.Attributes {
			if setsTerragruntConfigFile(root.goos, name) {
				origin := fmt.Sprintf("The variable %s of terramate.config.run.env in %s", name, parentTree.Dir())
				root.tgWarnings = append(root.tgWarnings, func() { tg.WarnOtherConfigFile(origin) })
			}
		}
	}
	if unread := filesResult.TgUnreadRootFile; unread != "" {
		used := filesResult.TgRootFile
		root.tgWarnings = append(root.tgWarnings, func() { tg.WarnUnreadRootFile(cfgdir, used, unread) })
	}
	if filesResult.TgRootFile != "" {
		root.tgTrees = append(root.tgTrees, parentTree)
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

// HasTerragruntStacks returns true if a stack has a Terragrunt configuration.
// [LoadAllStacks] computes it, or the first call if no stacks were loaded.
func (root *Root) HasTerragruntStacks() bool {
	if root.hasTerragruntStacks == nil {
		has := slices.ContainsFunc(root.tree.Stacks(), (*Tree).IsTerragruntModule)
		root.hasTerragruntStacks = &has
	}
	return *root.hasTerragruntStacks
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
