// Copyright 2023 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package run

import (
	"cmp"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/rs/zerolog/log"
	"github.com/terramate-io/terramate/config"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/printer"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/run/dag"
	"golang.org/x/exp/slices"
)

// Sort computes the final execution order for the given list of stacks.
// In the case of multiple possible orders, it returns the lexicographic sorted path.
func Sort[S ~[]E, E any](root *config.Root, items S, getStack func(E) *config.Stack) (string, error) {
	d, reason, err := buildValidStackDAG(root, items, getStack)
	if err != nil {
		return reason, err
	}

	getStackDir := func(s E) string {
		return getStack(s).Dir.String()
	}

	order := d.Order()
	orderLookup := make(map[string]int, len(order))
	for idx, id := range order {
		s, err := d.Node(id)
		if err != nil {
			return "", fmt.Errorf("calculating run-order: %w", err)
		}
		orderLookup[s.Dir.String()] = idx
	}

	slices.SortStableFunc(items, func(a, b E) int {
		return cmp.Compare(orderLookup[getStackDir(a)], orderLookup[getStackDir(b)])
	})

	return "", nil
}

// BuildDAGFromStacks computes the final, reduced dag for the given list of stacks.
func BuildDAGFromStacks[S ~[]E, E any](root *config.Root, items S, getStack func(E) *config.Stack) (*dag.DAG[E], string, error) {
	d, reason, err := buildValidStackDAG(root, items, getStack)
	if err != nil {
		return nil, reason, err
	}

	getStackDir := func(s E) string {
		return getStack(s).Dir.String()
	}

	// Minimize graph by removing stacks that were only pulled in for ordering,
	// but are not executed.
	d.Reduce(func(id dag.ID) bool {
		s, err := d.Node(id)
		if err != nil {
			return false
		}
		return !slices.ContainsFunc(items, func(item E) bool {
			return getStackDir(item) == s.Dir.String()
		})
	})

	itemLookup := make(map[string]E, len(items))
	for _, item := range items {
		itemLookup[getStackDir(item)] = item
	}

	// Transform from DAG of stacks to their corresponding E value.
	// We have to build the DAG with stacks first, because for the nodes that were pulled in
	// as depdencies, we have no E value (i.e. these are not in items).
	// After the graph has been reduced, we can look up the corresponding E values.
	newD, err := dag.Transform[E](d, func(_ dag.ID, s *config.Stack) (E, error) {
		e, found := itemLookup[s.Dir.String()]
		if !found {
			return e, fmt.Errorf("failed to transform run-order graph")
		}
		return e, nil
	})
	if err != nil {
		return nil, "", err
	}

	return newD, "", nil
}

func buildValidStackDAG[S ~[]E, E any](
	root *config.Root,
	items S,
	getStack func(E) *config.Stack,
) (*dag.DAG[*config.Stack], string, error) {
	slices.SortStableFunc(items, func(a, b E) int {
		return strings.Compare(getStack(a).Dir.String(), getStack(b).Dir.String())
	})

	selected := make([]project.Path, len(items))
	for i, item := range items {
		selected[i] = getStack(item).Dir
	}
	return buildOrderDAG(root, selected)
}

// stackOrder holds the order constraints of a stack, resolved to the
// directories of the stacks they name.
type stackOrder struct {
	stack    *config.Stack
	before   []string // stacks that run after this stack
	after    []string // stacks that run before this stack
	warnings []string
	// logWarnings are logged, not printed, as root.StacksByPaths does.
	logWarnings []string
	err         error
}

// buildOrderDAG builds the run order DAG of the selected stacks.
//
// The DAG holds the connected subgraph of the selected stacks: every stack
// that a selected stack orders itself against, every stack that orders itself
// against a selected stack, and so on, in both directions. Every stack on a
// chain of constraints between two selected stacks is part of it, so their
// order respects the whole chain, whatever else is selected.
//
// It is the graph of BuildOrderGraph, checked for cycles.
func buildOrderDAG(root *config.Root, selected []project.Path) (*dag.DAG[*config.Stack], string, error) {
	d, err := BuildOrderGraph(root, selected)
	if err != nil {
		return nil, "", err
	}
	reason, err := d.Validate()
	if err != nil {
		return nil, reason, err
	}
	return d, "", nil
}

// BuildOrderGraph builds the graph of the run order of the selected stacks,
// without checking it for cycles: an edge from a to b means that a runs
// before b.
//
// The graph holds the connected subgraph of the selected stacks, in both
// directions. It has one edge per stack named in a before or after attribute,
// and one edge from the nearest parent stack to each nested stack: a parent
// stack runs before the stacks nested deeper through the stacks in between.
//
// The edges are added by stack path, so the result does not depend on which
// copy of a stack the caller holds. Warnings and errors are only reported for
// the stacks in the subgraph.
func BuildOrderGraph(root *config.Root, selected []project.Path) (*dag.DAG[*config.Stack], error) {
	logger := log.With().
		Str("action", "run.BuildOrderGraph()").
		Str("root", root.HostDir()).
		Logger()

	d := dag.New[*config.Stack]()
	if len(selected) == 0 {
		// Nothing to order: load no stacks, as an unrelated stack must not
		// fail an empty selection.
		return d, nil
	}

	trees := root.Tree().Stacks()
	orders := make(map[string]*stackOrder, len(trees))
	for _, tree := range trees {
		st, err := tree.Stack()
		if err != nil {
			return nil, err
		}
		orders[st.Dir.String()] = resolveStackOrder(root, st)
	}

	// runsBefore[a] holds the stacks that run after a, adjacent[a] the stacks
	// connected to a in either direction.
	runsBefore := map[string]map[string]struct{}{}
	adjacent := map[string]map[string]struct{}{}
	addEdge := func(from, to string) {
		if runsBefore[from] == nil {
			runsBefore[from] = map[string]struct{}{}
		}
		runsBefore[from][to] = struct{}{}
		for _, pair := range [][2]string{{from, to}, {to, from}} {
			if adjacent[pair[0]] == nil {
				adjacent[pair[0]] = map[string]struct{}{}
			}
			adjacent[pair[0]][pair[1]] = struct{}{}
		}
	}

	for dir, order := range orders {
		for _, other := range order.before {
			addEdge(dir, other)
		}
		for _, other := range order.after {
			addEdge(other, dir)
		}
		for parent := order.stack.Dir.Dir(); parent.String() != "/"; parent = parent.Dir() {
			if _, ok := orders[parent.String()]; ok {
				addEdge(parent.String(), dir)
				break
			}
		}
	}

	inSubgraph := map[string]struct{}{}
	var pending []string
	for _, dir := range selected {
		if _, ok := inSubgraph[dir.String()]; !ok {
			inSubgraph[dir.String()] = struct{}{}
			pending = append(pending, dir.String())
		}
	}
	for len(pending) > 0 {
		dir := pending[0]
		pending = pending[1:]
		for other := range adjacent[dir] {
			if _, ok := inSubgraph[other]; !ok {
				inSubgraph[other] = struct{}{}
				pending = append(pending, other)
			}
		}
	}

	subgraph := make([]string, 0, len(inSubgraph))
	for dir := range inSubgraph {
		subgraph = append(subgraph, dir)
	}
	slices.Sort(subgraph)

	errs := errors.L()
	for _, dir := range subgraph {
		order, ok := orders[dir]
		if !ok {
			continue
		}
		for _, warning := range order.warnings {
			printer.Stderr.Warn(warning)
		}
		for _, warning := range order.logWarnings {
			logger.Warn().Str("stack", dir).Msg(warning)
		}
		errs.Append(order.err)
	}
	if err := errs.AsError(); err != nil {
		return nil, err
	}

	for _, dir := range subgraph {
		order, ok := orders[dir]
		if !ok {
			return nil, errors.E("calculating run-order: %s is not a stack", dir)
		}

		descendants := make([]string, 0, len(runsBefore[dir]))
		for other := range runsBefore[dir] {
			descendants = append(descendants, other)
		}
		slices.Sort(descendants)

		logger.Debug().
			Str("stack", dir).
			Strs("runs_before", descendants).
			Msg("Add new node to DAG.")

		ids := make([]dag.ID, len(descendants))
		for i, other := range descendants {
			ids[i] = dag.ID(other)
		}
		if err := d.AddNode(dag.ID(dir), order.stack, ids, nil); err != nil {
			return nil, errors.E(err, "stack %q: failed to build DAG", dir)
		}
	}
	return d, nil
}

// resolveStackOrder resolves the before and after constraints of a stack to
// the directories of the stacks they name.
func resolveStackOrder(root *config.Root, s *config.Stack) *stackOrder {
	order := &stackOrder{stack: s}
	errs := errors.L()

	resolve := func(fieldname string, paths []string) []string {
		// Keep the paths that resolved even if others failed: they still
		// connect the stack to the subgraph, so its error gets reported.
		resolved, warnings, err := resolveOrderPaths(root, s, fieldname, paths)
		order.warnings = append(order.warnings, warnings...)
		errs.Append(err)

		var dirs []string
		seen := map[string]struct{}{}
		for _, p := range resolved {
			var abspath project.Path
			if path.IsAbs(p) {
				abspath = project.NewPath(p)
			} else {
				abspath = project.NewPath(path.Join(s.Dir.String(), p))
			}
			node, ok := root.Lookup(abspath)
			if !ok {
				order.logWarnings = append(order.logWarnings,
					fmt.Sprintf("path %s not found in configuration", abspath))
				continue
			}
			for _, tree := range node.Stacks() {
				dir := tree.Dir().String()
				if _, ok := seen[dir]; !ok {
					seen[dir] = struct{}{}
					dirs = append(dirs, dir)
				}
			}
		}
		return dirs
	}

	order.after = resolve("after", s.After)
	order.before = resolve("before", s.Before)
	if err := errs.AsError(); err != nil {
		order.err = errors.E(err, "stack %q: invalid run order", s.Dir.String())
	}
	return order
}

// resolveOrderPaths resolves the paths of an order attribute of a stack.
// Tags are resolved to the paths of the stacks that have them. Paths that do
// not exist or are not directories are dropped with a warning. Invalid tag
// filters are returned as errors, together with the paths that resolved.
func resolveOrderPaths(root *config.Root, s *config.Stack, fieldname string, paths []string) ([]string, []string, error) {
	var warnings []string
	errs := errors.L()
	uniqPaths := map[string]struct{}{}
	for _, pathstr := range paths {
		if strings.HasPrefix(pathstr, "tag:") {
			filter := strings.TrimPrefix(pathstr, "tag:")
			stacksPaths, err := root.StacksByTagsFilters([]string{filter})
			if err != nil {
				errs.Append(errors.E(err, "invalid order entry %q", pathstr))
				continue
			}
			for _, stackPath := range stacksPaths {
				uniqPaths[stackPath.String()] = struct{}{}
			}
			continue
		}

		var abspath string
		if path.IsAbs(pathstr) {
			abspath = filepath.Join(root.HostDir(), filepath.FromSlash(pathstr))
		} else {
			abspath = filepath.Join(s.HostDir(root), filepath.FromSlash(pathstr))
		}
		st, err := os.Stat(abspath)
		if err != nil {
			log.Debug().Str("path", pathstr).Err(err).Msgf("Invalid stack.%s path", fieldname)
			warnings = append(warnings,
				fmt.Sprintf("Stack %s references an invalid path (%s) in the '%s' attribute", s.Dir, pathstr, fieldname),
			)
		} else if !st.IsDir() {
			warnings = append(warnings,
				fmt.Sprintf("Stack %s references a path (%s) that is not a directory in the '%s' attribute",
					s.Dir, pathstr, fieldname),
			)
		} else {
			uniqPaths[pathstr] = struct{}{}
		}
	}

	cleanpaths := make([]string, 0, len(uniqPaths))
	for p := range uniqPaths {
		cleanpaths = append(cleanpaths, p)
	}
	slices.Sort(cleanpaths)
	return cleanpaths, warnings, errs.AsError()
}

// BuildDAG builds a run order DAG for the given stack.
func BuildDAG(
	d *dag.DAG[*config.Stack],
	root *config.Root,
	s *config.Stack,
	descendantsName string,
	getDescendants func(config.Stack) []string,
	ancestorsName string,
	getAncestors func(config.Stack) []string,
	visited dag.Visited,
) error {
	logger := log.With().
		Str("action", "run.BuildDAG()").
		Stringer("stack", s.Dir).
		Logger()

	if _, ok := visited[dag.ID(s.Dir.String())]; ok {
		return nil
	}

	visited[dag.ID(s.Dir.String())] = struct{}{}

	computePaths := func(fieldname string, paths []string) ([]string, error) {
		cleanpaths, warnings, err := resolveOrderPaths(root, s, fieldname, paths)
		for _, warning := range warnings {
			printer.Stderr.Warn(warning)
		}
		return cleanpaths, err
	}

	errs := errors.L()
	ancestorPaths, err := computePaths(ancestorsName, getAncestors(*s))
	errs.Append(err)
	descendantPaths, err := computePaths(descendantsName, getDescendants(*s))
	errs.Append(err)

	if err := errs.AsError(); err != nil {
		return err
	}

	ancestorStacks, err := config.StacksFromTrees(root.StacksByPaths(s.Dir, ancestorPaths...))
	if err != nil {
		return errors.E(err, "stack %q: failed to load the \"%s\" stacks",
			s, ancestorsName)
	}
	descendantStacks, err := config.StacksFromTrees(root.StacksByPaths(s.Dir, descendantPaths...))
	if err != nil {
		return errors.E(err, "stack %q: failed to load the \"%s\" stacks",
			s, descendantsName)
	}

	logger.Debug().Msg("Add new node to DAG.")

	err = d.AddNode(dag.ID(s.Dir.String()), s, toids(descendantStacks), toids(ancestorStacks))
	if err != nil {
		return errors.E("stack %q: failed to build DAG: %w", s, err)
	}

	stacks := config.List[*config.SortableStack]{}
	stacks = append(stacks, ancestorStacks...)
	stacks = append(stacks, descendantStacks...)

	for _, elem := range stacks {
		logger = log.With().
			Str("action", "run.BuildDAG()").
			Str("path", root.HostDir()).
			Stringer("stack", elem.Dir()).
			Logger()

		if _, ok := visited[dag.ID(elem.Dir().String())]; ok {
			continue
		}

		err = BuildDAG(d, root, elem.Stack, descendantsName, getDescendants,
			ancestorsName, getAncestors, visited)
		if err != nil {
			return errors.E(err, "stack %q: failed to build DAG", elem)
		}
	}
	return nil
}

func toids(values config.List[*config.SortableStack]) []dag.ID {
	ids := make([]dag.ID, 0, len(values))
	for _, v := range values {
		ids = append(ids, dag.ID(v.Dir().String()))
	}
	return ids
}
