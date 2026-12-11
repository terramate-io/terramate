// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg

import (
	"path/filepath"
	"slices"
	"strings"
)

// FeatureFlags returns the feature flags, as KEY=VALUE, that the command line
// sets if it runs Terragrunt. The options that set them are --feature,
// -feature and, before Terragrunt 1.0, --terragrunt-feature, with the value
// after "=" or in the next argument.
func FeatureFlags(command []string) []string {
	return flagValues(command, "--feature", "-feature", "--terragrunt-feature", "-terragrunt-feature")
}

// ConfigFlags returns the Terragrunt configuration files that the command line
// names if it runs Terragrunt. The options that name them are --config,
// -config and, before Terragrunt 1.0, --terragrunt-config, with the value
// after "=" or in the next argument.
func ConfigFlags(command []string) []string {
	return flagValues(command, "--config", "-config", "--terragrunt-config", "-terragrunt-config")
}

// flagValues returns the values of the options of Terragrunt in names that
// the command line sets if it runs Terragrunt. The options after "--" go to
// OpenTofu or Terraform.
func flagValues(command []string, names ...string) []string {
	if len(command) == 0 || !isTerragrunt(command[0]) {
		return nil
	}
	var values []string
	args := command[1:]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		name, value, hasValue := strings.Cut(arg, "=")
		if !slices.Contains(names, name) {
			continue
		}
		if !hasValue {
			if i+1 == len(args) {
				break
			}
			i++
			value = args[i]
		}
		values = append(values, value)
	}
	return values
}

// isTerragrunt tells if the program is Terragrunt.
func isTerragrunt(program string) bool {
	name := strings.ToLower(filepath.Base(program))
	return strings.TrimSuffix(name, ".exe") == "terragrunt"
}
