// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package engine

import (
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestDependencyGraphWithoutOtherDependencies(t *testing.T) {
	t.Parallel()

	stacks := []string{"/a", "/b", "/c", "/d", "/e", "/f"}
	graph := &DependencyGraph{
		dependencies:      map[string][]string{},
		dependents:        map[string][]string{},
		unresolved:        map[string]string{},
		otherDependencies: map[string]map[string]struct{}{},
	}
	for _, stack := range stacks {
		graph.dependencies[stack] = []string{}
		graph.dependents[stack] = []string{}
	}
	// A chain of dependencies of all versions: f -> e -> ... -> a.
	for i := 1; i < len(stacks); i++ {
		graph.addDependency(stacks[i], stacks[i-1])
	}
	// Only some versions have these: a dependency of all versions stays
	// one of all versions.
	graph.addOtherDependency("/f", "/a")
	graph.addOtherDependency("/c", "/b")
	graph.addOtherDependency("/a", "/f")

	sorted := func(paths []string) []string {
		slices.Sort(paths)
		return paths
	}
	if diff := cmp.Diff([]string{"/a", "/e"}, sorted(graph.GetDirectDependencies("/f"))); diff != "" {
		t.Fatalf("dependencies of /f (-want +got):\n%s", diff)
	}

	// The graph is not changed, and the copy has the dependents of all
	// stacks, whatever the order of the stacks.
	for range 20 {
		certain := graph.withoutOtherDependencies()
		for i, stack := range stacks {
			var wantDeps, wantDependents []string
			if i > 0 {
				wantDeps = []string{stacks[i-1]}
			}
			if i < len(stacks)-1 {
				wantDependents = []string{stacks[i+1]}
			}
			if diff := cmp.Diff(wantDeps, certain.GetDirectDependencies(stack), cmpEmpty); diff != "" {
				t.Fatalf("dependencies of %s (-want +got):\n%s", stack, diff)
			}
			if diff := cmp.Diff(wantDependents, certain.GetDirectDependents(stack), cmpEmpty); diff != "" {
				t.Fatalf("dependents of %s (-want +got):\n%s", stack, diff)
			}
		}
		if cycles := certain.DetectCycles(); len(cycles) != 0 {
			t.Fatalf("unexpected cycles: %v", cycles)
		}
	}
	if len(graph.DetectCycles()) == 0 {
		t.Fatal("the dependencies of all versions together form a cycle")
	}
}

// cmpEmpty compares an empty slice equal to a nil slice.
var cmpEmpty = cmp.Comparer(func(a, b []string) bool {
	return slices.Equal(a, b)
})
