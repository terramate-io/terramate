// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/terramate-io/hcl/v2"
)

// versionSplit tells how Terragrunt versions split on a configuration:
// the later versions evaluate it one way, the older versions another way.
type versionSplit struct {
	// reason tells why the versions disagree.
	reason string

	// later and older name the versions of each side.
	later, older string
}

// featureSplit is the split of Terragrunt versions on the feature flags of
// the environment and of the command line.
var featureSplit = versionSplit{
	reason: "Terragrunt versions disagree on this configuration: " +
		"Terragrunt 0.82.0 merges the feature flags of --feature into the ones of " +
		"TG_FEATURE and TERRAGRUNT_FEATURE, later versions take only the ones of --feature",
	later: "Terragrunt 0.88.0 and later",
	older: "Terragrunt 0.82.0",
}

// unitFeaturesSplit is the split of Terragrunt versions on the feature flags
// of the files that a configuration includes or reads.
var unitFeaturesSplit = versionSplit{
	reason: "Terragrunt versions disagree on this configuration: " +
		"Terragrunt 0.91.3 and earlier evaluate the feature flags of the files that a unit " +
		"includes or reads with the feature flags of the unit, later versions with their own",
	later: "Terragrunt 1.0.0 and later",
	older: "Terragrunt 0.91.3 and earlier",
}

// autoincludeSplit is the split of Terragrunt versions on the autoinclude
// files.
var autoincludeSplit = versionSplit{
	reason: "Terragrunt versions disagree on this configuration: " +
		"Terragrunt 1.1.0 and later merge the autoinclude file " + autoincludeFileName +
		", older versions ignore it",
	later: "Terragrunt 1.1.0 and later",
	older: "Terragrunt before 1.1.0",
}

// combineFacts combines the facts of a configuration as the later versions
// of the split take it, with the facts older as the older versions take it.
// The result is on the safe side for change detection: a change that
// changes the module in either version changes it. A configuration that
// either version loads is loaded.
//
// The files that either reads, the files that either looks for, and the
// dependencies of either are taken. The dependencies that only the older
// versions have do not order the module. What cannot be taken from both,
// like a different source, is a read that cannot be determined, so that any
// change changes the module. If one fails and the other does not, the facts
// of the other are taken, with such a read. If both fail, the error of the
// later versions is returned.
func combineFacts(cfgfile string, split versionSplit, facts *Facts, err error, older *Facts, olderErr error) (*Facts, error) {
	disagree := Undetermined{
		Range:  hcl.Range{Filename: cfgfile, Start: hcl.InitialPos, End: hcl.InitialPos},
		Reason: split.reason,
	}
	// disagreeing returns the facts of one version, with a read that
	// tells what the other version does instead.
	disagreeing := func(facts *Facts, other string) *Facts {
		combined := *facts
		combined.Undetermined = slices.Concat(facts.Undetermined, []Undetermined{{
			Range:  disagree.Range,
			Reason: split.reason + "; " + other,
		}})
		return &combined
	}
	switch {
	case err != nil && olderErr != nil:
		return nil, err
	case err != nil:
		if !older.IsModule {
			// The configuration is no module for the older versions,
			// which load it, and the later versions fail on it.
			return older, nil
		}
		return disagreeing(older, split.later+" fail: "+err.Error()), nil
	case olderErr != nil:
		if !facts.IsModule {
			return facts, nil
		}
		return disagreeing(facts, split.older+" fails: "+olderErr.Error()), nil
	}

	switch {
	case !facts.IsModule && !older.IsModule:
		return facts, nil
	case !facts.IsModule:
		return disagreeing(older, "for "+split.later+", the configuration is no module"), nil
	case !older.IsModule:
		return disagreeing(facts, "for "+split.older+", the configuration is no module"), nil
	}

	combined := &Facts{
		IsModule:                    true,
		Source:                      facts.Source,
		UndeterminedSource:          facts.UndeterminedSource,
		Dependencies:                facts.Dependencies,
		DependenciesPaths:           facts.DependenciesPaths,
		Includes:                    slices.Clone(facts.Includes),
		Reads:                       unionPaths(facts.Reads, older.Reads),
		LoadReads:                   unionPaths(facts.LoadReads, older.LoadReads),
		Undetermined:                slices.Clone(facts.Undetermined),
		UnresolvedDependencies:      facts.UnresolvedDependencies,
		UnresolvedDependenciesPaths: facts.UnresolvedDependenciesPaths,
		Env:                         unionPaths(facts.Env, older.Env),
		RunsCommands:                facts.RunsCommands || older.RunsCommands,
		Warnings:                    facts.Warnings,
		OtherDependencies:           slices.Clone(facts.OtherDependencies),
		OtherUnresolvedDependencies: slices.Clone(facts.OtherUnresolvedDependencies),
	}
	if facts.UndeterminedSource != nil && older.UndeterminedSource == nil {
		// The older versions determine the source and load the module, so
		// it is loaded with their source. The disagreement below makes any
		// change change the module.
		combined.Source, combined.UndeterminedSource = older.Source, nil
	}
	addUndetermined := func(u Undetermined) {
		if !slices.Contains(combined.Undetermined, u) {
			combined.Undetermined = append(combined.Undetermined, u)
		}
	}
	for _, u := range older.Undetermined {
		addUndetermined(u)
	}
	if older.Source != facts.Source || (older.UndeterminedSource == nil) != (facts.UndeterminedSource == nil) {
		addUndetermined(disagree)
		// The module of the older versions is in their local source, which
		// is read as a whole, so that a change of it changes the module.
		if dir, ok := localSourceDir(cfgfile, older.Source); ok && older.UndeterminedSource == nil {
			combined.Reads = unionPaths(combined.Reads, []string{dir})
		}
	}

	// The dependencies that only the older versions have are change
	// triggers. One that they cannot determine leaves the triggers
	// incomplete, so any change changes the module, and it is kept, so
	// that what follows the dependencies knows that they are incomplete.
	// Their dependencies paths only order the module, and a dependency
	// of only some versions orders it not.
	for _, dir := range slices.Concat(older.Dependencies, older.OtherDependencies) {
		if !slices.Contains(facts.Dependencies, dir) && !slices.Contains(combined.OtherDependencies, dir) {
			combined.OtherDependencies = append(combined.OtherDependencies, dir)
		}
	}
	sort.Strings(combined.OtherDependencies)
	for _, u := range slices.Concat(older.UnresolvedDependencies, older.OtherUnresolvedDependencies) {
		if !slices.Contains(facts.UnresolvedDependencies, u) {
			addUndetermined(u)
			if !slices.Contains(combined.OtherUnresolvedDependencies, u) {
				combined.OtherUnresolvedDependencies = append(combined.OtherUnresolvedDependencies, u)
			}
		}
	}
	// The included files of either are taken, in their order. Only the
	// later versions merge autoinclude files.
	for _, inc := range older.Includes {
		if !slices.Contains(combined.Includes, inc) {
			combined.Includes = append(combined.Includes, inc)
		}
	}
	for _, w := range older.Warnings {
		if !slices.Contains(combined.Warnings, w) {
			combined.Warnings = append(combined.Warnings, w)
		}
	}

	absent := unionPaths(facts.Absent, older.Absent)
	for _, path := range absent {
		if _, found := slices.BinarySearch(combined.Reads, path); !found {
			combined.Absent = append(combined.Absent, path)
		}
	}
	sortUndetermined(combined.Undetermined)
	return combined, nil
}

// localSourceDir returns the directory of the module of the configuration
// cfgfile, if its source is local: a path relative to the directory of the
// configuration, as OpenTofu takes it, or an absolute path that TG_SOURCE or
// TG_SOURCE_MAP redirect it to.
func localSourceDir(cfgfile, source string) (string, bool) {
	if !strings.HasPrefix(source, "./") && !strings.HasPrefix(source, "../") && !filepath.IsAbs(source) {
		return "", false
	}
	return resolvePath(filepath.Dir(cfgfile), source), true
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
