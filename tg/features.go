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
	return flagValues(command, featureOptions...)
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

// featureOptions are the options that set feature flags.
var featureOptions = []string{"--feature", "-feature", "--terragrunt-feature", "-terragrunt-feature"}

// FeatureArgs returns the arguments of a command line that FeatureFlags
// needs, when the values of some arguments are not known yet: the program,
// and the arguments that can set feature flags, with the arguments that can
// be their values or end the options of Terragrunt. Once their values are
// known, FeatureFlags gives the same flags for them as for the whole command
// line. It returns nil if the command line cannot set feature flags.
//
// The function known returns the start of the value of an argument that is
// known, and if that is the whole value.
func FeatureArgs(command []string, known func(arg string) (prefix string, whole bool)) []string {
	if len(command) == 0 {
		return nil
	}
	if program, whole := known(command[0]); whole && !isTerragrunt(program) {
		return nil
	}
	// An argument that is not known can be an option that takes the next
	// argument as its value, or not, so the arguments are read both ways:
	// readAsArg tells if some reading takes an argument as an argument and
	// not as the value of an option, and keep if some reading needs it.
	readAsArg := make([]bool, len(command)+2)
	keep := make([]bool, len(command))
	readAsArg[1] = true
	options := false
	for i := 1; i < len(command); i++ {
		if !readAsArg[i] {
			continue
		}
		prefix, whole := known(command[i])
		if whole && prefix == "--" {
			// The options of Terragrunt end here, in this reading.
			continue
		}
		// An argument that is not known can also be "--". The start of
		// such an argument is a start of "--feature" too, so it is kept.
		option, bare := canBeFeatureOption(prefix, whole)
		if !option {
			readAsArg[i+1] = true
			continue
		}
		keep[i] = true
		options = true
		if !bare {
			readAsArg[i+1] = true
			continue
		}
		// The value can be the next argument.
		if i+1 < len(command) {
			keep[i+1] = true
		}
		readAsArg[i+2] = true
		if !whole {
			readAsArg[i+1] = true
		}
	}
	if !options {
		return nil
	}
	args := []string{command[0]}
	for i := 1; i < len(command); i++ {
		if keep[i] {
			args = append(args, command[i])
		}
	}
	return args
}

// canBeFeatureOption tells if an argument, whose value starts with prefix or
// is prefix if whole, can be an option that sets feature flags, and if it can
// be one without a value.
func canBeFeatureOption(prefix string, whole bool) (option, bare bool) {
	for _, name := range featureOptions {
		if whole {
			if prefix == name {
				return true, true
			}
			if strings.HasPrefix(prefix, name+"=") {
				option = true
			}
			continue
		}
		if strings.HasPrefix(name, prefix) {
			return true, true
		}
		if strings.HasPrefix(prefix, name+"=") {
			option = true
		}
	}
	return option, false
}

// isTerragrunt tells if the program is Terragrunt. On Windows, the program
// can have an extension that makes it run, as the shims of version managers
// do, and the case of a name does not matter. The extensions are those that
// Terramate looks Terragrunt up with when PATHEXT is not set. They count on
// every operating system: they name no other program there.
func isTerragrunt(program string) bool {
	name := strings.ToLower(filepath.Base(program))
	if ext := filepath.Ext(name); slices.Contains(executableExts, ext) {
		name = strings.TrimSuffix(name, ext)
	}
	return name == "terragrunt"
}

// executableExts are the extensions of the programs that Windows runs, as
// run.LookPath takes them when PATHEXT is not set. The run package imports
// this one, so the list is not shared.
var executableExts = []string{".com", ".exe", ".bat", ".cmd"}
