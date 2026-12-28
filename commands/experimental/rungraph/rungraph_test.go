// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package rungraph

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/terramate-io/terramate/config"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/run/dag"
)

// TestDrawGraphDrawsEachStackOnce draws a graph in which each stack has two
// paths to the stack before it: /d0 <- (/aN, /bN) <- /dN. Drawing a stack once
// per path doubles the work with each level, and 40 levels never finish.
func TestDrawGraphDrawsEachStackOnce(t *testing.T) {
	t.Parallel()

	const levels = 40

	graph := dag.New[*config.Stack]()
	add := func(dir string, ancestors ...string) {
		ids := make([]dag.ID, len(ancestors))
		for i, a := range ancestors {
			ids[i] = dag.ID(a)
		}
		st := &config.Stack{Dir: project.NewPath(dir), Name: dir}
		if err := graph.AddNode(dag.ID(dir), st, nil, ids); err != nil {
			t.Fatal(err)
		}
	}
	add("/d0")
	for i := 1; i <= levels; i++ {
		prev := fmt.Sprintf("/d%d", i-1)
		a, b := fmt.Sprintf("/a%d", i), fmt.Sprintf("/b%d", i)
		add(a, prev)
		add(b, prev)
		add(fmt.Sprintf("/d%d", i), a, b)
	}

	type result struct {
		edges int
		err   error
	}
	done := make(chan result, 1)
	go func() {
		g, err := drawGraph(graph, func(s *config.Stack) string { return s.Name })
		if err != nil {
			done <- result{err: err}
			return
		}
		done <- result{edges: strings.Count(g.String(), "->")}
	}()

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		if want := 4 * levels; r.edges != want {
			t.Fatalf("got %d edges, want %d", r.edges, want)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("drawing the graph did not finish: stacks are drawn once per path")
	}
}
