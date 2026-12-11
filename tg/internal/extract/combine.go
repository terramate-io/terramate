// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"slices"
	"sort"

	"github.com/terramate-io/hcl/v2"
)

// reasonVersionsDisagree is why the reads of a configuration cannot be
// determined when Terragrunt versions take its feature flags differently.
const reasonVersionsDisagree = "Terragrunt versions disagree on this configuration: " +
	"Terragrunt 0.82.0 merges the feature flags of --feature into the ones of " +
	"TG_FEATURE and TERRAGRUNT_FEATURE, later versions take only the ones of --feature"

// combineFacts combines the facts of a configuration as Terragrunt 0.88.0
// and later take its feature flags, with the facts merged, as Terragrunt
// 0.82.0 takes them. The result is on the safe side for change
// detection: a change that changes the module in either version changes it.
// A configuration that either version loads is loaded.
//
// The files that either reads, the files that either looks for, and the
// dependencies of either are taken. The dependencies that only 0.82.0 has
// do not order the module. What cannot be taken from both, like a different
// source, is a read that cannot be determined, so that any change changes
// the module. If one fails and the other does not, the facts of the other
// are taken, with such a read. If both fail, the error of the later
// versions is returned.
func combineFacts(cfgfile string, facts *Facts, err error, merged *Facts, mergedErr error) (*Facts, error) {
	disagree := Undetermined{
		Range:  hcl.Range{Filename: cfgfile, Start: hcl.InitialPos, End: hcl.InitialPos},
		Reason: reasonVersionsDisagree,
	}
	// disagreeing returns the facts of one version, with a read that
	// tells what the other version does instead.
	disagreeing := func(facts *Facts, other string) *Facts {
		combined := *facts
		combined.Undetermined = slices.Concat(facts.Undetermined, []Undetermined{{
			Range:  disagree.Range,
			Reason: reasonVersionsDisagree + "; " + other,
		}})
		return &combined
	}
	switch {
	case err != nil && mergedErr != nil:
		return nil, err
	case err != nil:
		if !merged.IsModule {
			// The configuration is no module for 0.82.0, which loads it,
			// and later versions fail on it.
			return merged, nil
		}
		return disagreeing(merged, "Terragrunt 0.88.0 and later fail: "+err.Error()), nil
	case mergedErr != nil:
		if !facts.IsModule {
			return facts, nil
		}
		return disagreeing(facts, "Terragrunt 0.82.0 fails: "+mergedErr.Error()), nil
	}

	switch {
	case !facts.IsModule && !merged.IsModule:
		return facts, nil
	case !facts.IsModule:
		return disagreeing(merged, "for Terragrunt 0.88.0 and later, the configuration is no module"), nil
	case !merged.IsModule:
		return disagreeing(facts, "for Terragrunt 0.82.0, the configuration is no module"), nil
	}

	combined := &Facts{
		IsModule:                    true,
		Source:                      facts.Source,
		Dependencies:                facts.Dependencies,
		DependenciesPaths:           facts.DependenciesPaths,
		Includes:                    slices.Clone(facts.Includes),
		Reads:                       unionPaths(facts.Reads, merged.Reads),
		Undetermined:                slices.Clone(facts.Undetermined),
		UnresolvedDependencies:      facts.UnresolvedDependencies,
		UnresolvedDependenciesPaths: facts.UnresolvedDependenciesPaths,
		Env:                         unionPaths(facts.Env, merged.Env),
		RunsCommands:                facts.RunsCommands || merged.RunsCommands,
		Warnings:                    facts.Warnings,
	}
	addUndetermined := func(u Undetermined) {
		if !slices.Contains(combined.Undetermined, u) {
			combined.Undetermined = append(combined.Undetermined, u)
		}
	}
	for _, u := range merged.Undetermined {
		addUndetermined(u)
	}
	if merged.Source != facts.Source {
		addUndetermined(disagree)
	}

	// The dependencies that only 0.82.0 has are change triggers. One that
	// it cannot determine leaves the triggers incomplete, so any change
	// changes the module. Its dependencies paths only order the module.
	for _, dir := range merged.Dependencies {
		if !slices.Contains(facts.Dependencies, dir) && !slices.Contains(combined.OtherDependencies, dir) {
			combined.OtherDependencies = append(combined.OtherDependencies, dir)
		}
	}
	sort.Strings(combined.OtherDependencies)
	for _, u := range merged.UnresolvedDependencies {
		if !slices.Contains(facts.UnresolvedDependencies, u) {
			addUndetermined(u)
		}
	}
	// The includes do not depend on feature flags, as Terragrunt evaluates
	// them first. They are combined all the same, in their order.
	for _, inc := range merged.Includes {
		if !slices.Contains(combined.Includes, inc) {
			combined.Includes = append(combined.Includes, inc)
		}
	}
	for _, w := range merged.Warnings {
		if !slices.Contains(combined.Warnings, w) {
			combined.Warnings = append(combined.Warnings, w)
		}
	}

	absent := unionPaths(facts.Absent, merged.Absent)
	for _, path := range absent {
		if _, found := slices.BinarySearch(combined.Reads, path); !found {
			combined.Absent = append(combined.Absent, path)
		}
	}
	sortUndetermined(combined.Undetermined)
	return combined, nil
}

// unionPaths returns the sorted union of the sorted lists.
func unionPaths(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	union := slices.Concat(a, b)
	sort.Strings(union)
	return slices.Compact(union)
}
