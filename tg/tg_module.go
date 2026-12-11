// Copyright 2024 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg

import (
	"fmt"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/printer"
	"github.com/terramate-io/terramate/project"
)

const (
	// ErrParsing indicates there is an error parsing a Terragrunt file.
	ErrParsing errors.Kind = "parsing Terragrunt file"

	// ErrDependencyCycle indicates that the dependencies of Terragrunt modules
	// form a cycle.
	ErrDependencyCycle errors.Kind = "Terragrunt dependency cycle"
)

type (
	// Module is a Terragrunt module.
	Module struct {
		Path       project.Path  `json:"path"`
		Source     string        `json:"source"`
		ConfigFile project.Path  `json:"config"`
		After      project.Paths `json:"after"`

		// DependsOn are paths that, when changed, must mark the module as changed.
		DependsOn project.Paths `json:"depends_on,omitempty"`

		// DependencyBlocks are paths from Terragrunt dependency blocks (data dependencies).
		// These represent actual data dependencies and should widen scope for dependency flags.
		DependencyBlocks project.Paths `json:"dependency_blocks,omitempty"`

		// OtherDependencyBlocks are paths from the Terragrunt dependency
		// blocks that only some Terragrunt versions have, for example
		// because only Terragrunt 1.1.0 and later merge the autoinclude
		// file. They do not order the module, so that the dependencies of
		// different versions form no cycle, but the dependency filters
		// select them as dependencies of the module.
		OtherDependencyBlocks project.Paths `json:"other_dependency_blocks,omitempty"`

		// UndeterminedReads are the places where the module reads a file
		// whose path cannot be determined.
		UndeterminedReads []UndeterminedRead `json:"undetermined_reads,omitempty"`

		// SourceUnknown tells where and why the source of the module
		// cannot be determined, if it cannot. Source is then empty, and
		// the module can change with any file.
		SourceUnknown string `json:"source_unknown,omitempty"`

		// Absent are files that the module looks for and that do not exist.
		// A change that adds one, or that deleted one, changes the file
		// that the module reads.
		Absent project.Paths `json:"absent,omitempty"`

		// UnresolvedDependencies are the places where a dependency of the
		// module cannot be determined, so After, and DependencyBlocks if
		// one is a dependency block, are incomplete. A dependency block
		// that only some Terragrunt versions have leaves
		// OtherDependencyBlocks incomplete instead. Change detection does
		// not need them; ordering the modules and the dependency filters
		// do.
		UnresolvedDependencies []UnresolvedDependency `json:"unresolved_dependencies,omitempty"`

		// Env are the environment variables that the configuration of the
		// module looks up. In another environment, the module can differ.
		Env []string `json:"-"`

		// RunsCommands tells if the configuration of the module runs
		// commands. What they read from the environment is not known, so
		// the module can differ in any other environment.
		RunsCommands bool `json:"-"`

		// Warnings are about constructs of the configuration of the
		// module that Terramate accepts and some Terragrunt versions
		// reject. Loading the module prints them, once per place.
		Warnings []Warning `json:"-"`

		// FilesProcessed are the files that are a part of the configuration
		// of the module: the files that it includes.
		FilesProcessed map[string]struct{}
	}

	// Modules is a list of Module.
	Modules []*Module

	// UndeterminedRead is a place in the configuration of a module that reads
	// a file whose path Terramate cannot determine. Whether such a module is
	// affected by a change of files is not known.
	UndeterminedRead struct {
		// Range is the place in the configuration.
		Range hcl.Range `json:"range"`

		// Reason tells why the path is not known.
		Reason string `json:"reason"`
	}

	// UnresolvedDependency is a place in the configuration of a module where a
	// dependency cannot be determined.
	UnresolvedDependency struct {
		// Range is the place in the configuration.
		Range hcl.Range `json:"range"`

		// Reason tells why the dependency is not known.
		Reason string `json:"reason"`

		// DependencyBlock tells if the dependency is a dependency block,
		// whose outputs the module can read. Otherwise it is a path of
		// dependencies.paths, which only orders the module.
		DependencyBlock bool `json:"dependency_block"`
	}

	// Env is the environment that Terragrunt runs with, where it differs from
	// the environment of Terramate.
	Env struct {
		// Vars are environment variables that are set in addition to the ones
		// of Terramate, or instead of them.
		Vars map[string]string

		// Features are the feature flags that the command line of Terragrunt
		// sets, as KEY=VALUE.
		Features []string
	}
)

func warnDependencyOutsideProject(mod *Module, dep string, field string) {
	printer.Stderr.WarnWithDetails(fmt.Sprintf("Dependency outside of Terramate project detected in `%s` configuration. Ignoring.", field),
		errors.E("The Terragrunt module %s depends on the module at %s, which is located outside of the your current"+
			" Terramate project. To resolve this ensure the dependent module is part of your Terramate project.",
			mod.Path, dep),
	)
}
