// Copyright 2025 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package commands

// EngineRequirement is a requirement for commands that need the configuration to be loaded.
// Commands that don't have this requirement set may not call CLI.Engine().
type EngineRequirement struct {
	Experiments []string

	// TerragruntFeatures are the values of --terragrunt-feature, which
	// set feature flags of Terragrunt over the ones of TG_FEATURE.
	TerragruntFeatures []string
}

// RequireEngine creates a new EngineRequirement with the given options.
func RequireEngine(opts ...RequireEngineOpt) *EngineRequirement {
	req := &EngineRequirement{}
	for _, opt := range opts {
		opt(req)
	}
	return req
}

// RequireEngineOpt is the option type for RequireEngine().
type RequireEngineOpt func(*EngineRequirement)

// WithTerragruntFeatures an option for RequireEngine() to load the Terragrunt
// modules with the feature flags of --terragrunt-feature, if any.
func WithTerragruntFeatures(features []string) RequireEngineOpt {
	return func(req *EngineRequirement) {
		req.TerragruntFeatures = features
	}
}

// WithExperiments an option for RequireEngine() to require given experiments to be enabled.
// This is part of the engine requirement, because experiments are specified in the config.
func WithExperiments(names ...string) RequireEngineOpt {
	return func(req *EngineRequirement) {
		req.Experiments = names
	}
}
