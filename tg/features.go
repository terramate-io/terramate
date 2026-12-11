// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg

import (
	"path/filepath"
	"strings"
)

// FeatureFlags returns the feature flags, as KEY=VALUE, that the command line
// sets if it runs Terragrunt. The options that set them are --feature,
// -feature and, before Terragrunt 1.0, --terragrunt-feature, with the value
// after "=" or in the next argument.
func FeatureFlags(command []string) []string {
	if len(command) == 0 || !isTerragrunt(command[0]) {
		return nil
	}
	var features []string
	args := command[1:]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			// The rest goes to OpenTofu or Terraform.
			break
		}
		name, value, hasValue := strings.Cut(arg, "=")
		switch name {
		case "--feature", "-feature", "--terragrunt-feature", "-terragrunt-feature":
		default:
			continue
		}
		if !hasValue {
			if i+1 == len(args) {
				break
			}
			i++
			value = args[i]
		}
		features = append(features, value)
	}
	return features
}

// isTerragrunt tells if the program is Terragrunt.
func isTerragrunt(program string) bool {
	name := strings.ToLower(filepath.Base(program))
	return strings.TrimSuffix(name, ".exe") == "terragrunt"
}
