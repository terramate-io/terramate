// Copyright 2025 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

// Package rungraph provides the run-graph command.
package rungraph

import (
	"context"
	"io"
	"os"

	"github.com/emicklei/dot"
	"github.com/rs/zerolog/log"
	"github.com/terramate-io/terramate/commands"
	"github.com/terramate-io/terramate/config"
	"github.com/terramate-io/terramate/engine"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/printer"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/run"
	"github.com/terramate-io/terramate/run/dag"
	"github.com/terramate-io/terramate/stack"
)

// Spec is the command specification for the run-graph command.
type Spec struct {
	Label      string
	OutputFile string

	workingDir string
	engine     *engine.Engine
	printers   printer.Printers
}

// Name returns the name of the command.
func (s *Spec) Name() string { return "experimental run-graph" }

// Requirements returns the requirements of the command.
func (s *Spec) Requirements(context.Context, commands.CLI) any { return commands.RequireEngine() }

// Exec executes the run-graph command.
func (s *Spec) Exec(_ context.Context, cli commands.CLI) error {
	s.workingDir = cli.WorkingDir()
	s.engine = cli.Engine()
	s.printers = cli.Printers()

	var getLabel func(s *config.Stack) string

	logger := log.With().
		Str("action", "generateGraph()").
		Str("workingDir", s.workingDir).
		Logger()

	switch s.Label {
	case "stack.name":
		logger.Debug().Msg("Set label to stack name.")

		getLabel = func(s *config.Stack) string { return s.Name }
	case "stack.dir":
		logger.Debug().Msg("Set label stack directory.")

		getLabel = func(s *config.Stack) string { return s.Dir.String() }
	default:
		return errors.E(`-label expects the values "stack.name" or "stack.dir"`)
	}

	cfg := s.engine.Config()

	entries, err := stack.List(cfg, cfg.Tree())
	if err != nil {
		return errors.E(err, "listing stacks to build graph")
	}

	filteredStacks, err := s.engine.FilterStacks(entries, engine.ByWorkingDir())
	if err != nil {
		return err
	}

	selected := make([]project.Path, len(filteredStacks))
	for i, e := range filteredStacks {
		selected[i] = e.Stack.Dir
	}

	// The graph by which list --run-order and run order the stacks, without
	// the check for cycles: a cycle is drawn in red instead.
	graph, err := run.BuildOrderGraph(cfg, selected)
	if err != nil {
		return errors.E(err, "building order tree")
	}

	logger.Debug().Msg("Create new graph.")

	dotGraph, err := drawGraph(graph, getLabel)
	if err != nil {
		return err
	}

	logger.Debug().
		Msg("Set output of graph.")
	outFile := s.OutputFile
	var out io.Writer
	if outFile == "" {
		out = s.printers.Stdout
	} else {
		f, err := os.Create(outFile)
		if err != nil {
			return errors.E(err, "opening file %s", outFile)
		}

		defer func() {
			_ = f.Close()
		}()

		out = f
	}

	logger.Debug().Msg("Write graph to output.")

	_, err = out.Write([]byte(dotGraph.String()))
	if err != nil {
		return errors.E(err, "writing output %s", outFile)
	}
	return nil
}

// drawGraph draws the stacks of graph and the edges between them.
func drawGraph(
	graph *dag.DAG[*config.Stack],
	getLabel func(s *config.Stack) string,
) (*dot.Graph, error) {
	dotGraph := dot.NewGraph(dot.Directed)
	visited := map[dag.ID]bool{}
	for _, id := range graph.IDs() {
		val, err := graph.Node(id)
		if err != nil {
			return nil, errors.E(err, "generating graph")
		}

		err = generateDot(dotGraph, graph, id, val, getLabel, visited)
		if err != nil {
			return nil, err
		}
	}
	return dotGraph, nil
}

func generateDot(
	dotGraph *dot.Graph,
	graph *dag.DAG[*config.Stack],
	id dag.ID,
	stackval *config.Stack,
	getLabel func(s *config.Stack) string,
	visited map[dag.ID]bool,
) error {
	// A stack can be reached through many paths: draw it and its ancestors
	// once, or the work doubles with each stack that has two paths to the
	// same ancestor.
	if visited[id] {
		return nil
	}
	visited[id] = true

	// Nodes are keyed by stack path: stacks can have the same label.
	descendant := dotGraph.Node(stackval.Dir.String()).Label(getLabel(stackval))
	for _, ancestor := range graph.AncestorsOf(id) {
		s, err := graph.Node(ancestor)
		if err != nil {
			return errors.E(err, "generating dot file")
		}
		ancestorNode := dotGraph.Node(s.Dir.String()).Label(getLabel(s))

		// we invert the graph here.

		edges := dotGraph.FindEdges(ancestorNode, descendant)
		if len(edges) == 0 {
			edge := dotGraph.Edge(ancestorNode, descendant)
			if graph.HasCycle(ancestor) {
				edge.Attr("color", "red")
				continue
			}
		}

		if graph.HasCycle(ancestor) {
			continue
		}

		err = generateDot(dotGraph, graph, ancestor, s, getLabel, visited)
		if err != nil {
			return err
		}
	}
	return nil
}
