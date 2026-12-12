// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/printer"
)

// unreadRootFilesWarned are the directories whose unread Terragrunt
// configuration file was already warned about.
var unreadRootFilesWarned sync.Map

// WarnUnreadRootFile warns, once per directory, that the directory dir has
// both default Terragrunt configuration files and that Terramate reads only
// the file used. Terragrunt before 1.2.3 reads the file unread when it runs
// in the directory, so Terramate can miss what that file uses.
func WarnUnreadRootFile(dir, used, unread string) {
	if _, warned := unreadRootFilesWarned.LoadOrStore(dir, struct{}{}); warned {
		return
	}
	printer.Stderr.WarnWithDetails(
		"Terramate reads "+used+" and not "+unread,
		errors.E("The directory %s has both %s and %s. Terramate reads %s, as Terragrunt 1.2.3 and later do. "+
			"Terragrunt before 1.2.3 reads %s when it runs in the directory, so Terramate can miss a change "+
			"to what that file uses. Remove one of the files.",
			dir, used, unread, used, unread),
	)
}

// configEnvVars are the environment variables that set the Terragrunt
// configuration file: TG_CONFIG, and TERRAGRUNT_CONFIG before Terragrunt 1.0.
var configEnvVars = []string{"TG_CONFIG", "TERRAGRUNT_CONFIG"}

// otherConfigWarned are the origins of another Terragrunt configuration file
// that were already warned about.
var otherConfigWarned sync.Map

// SetsConfigFile tells if the environment variable name sets the Terragrunt
// configuration file. The name is compared exactly: on Windows, where names
// are case-insensitive, it must be in upper case.
func SetsConfigFile(name string) bool {
	return slices.Contains(configEnvVars, name)
}

// WarnConfigEnv warns, once per variable, if the environment of Terramate sets
// the Terragrunt configuration file to another file than terragrunt.hcl.
func WarnConfigEnv() {
	for _, name := range configEnvVars {
		if file := os.Getenv(name); file != "" && file != defaultConfigFile {
			WarnOtherConfigFile(fmt.Sprintf("The environment variable %s=%s", name, file))
		}
	}
}

// WarnConfigFlags warns if the command line of Terragrunt names another
// configuration file than terragrunt.hcl.
func WarnConfigFlags(command []string) {
	warnConfigFlags(command, false)
}

// WarnLiteralConfigFlags does what WarnConfigFlags does for a command that
// is not evaluated yet, as the one of run --eval. It skips the values that
// are interpolated, which are only known once the command is evaluated.
func WarnLiteralConfigFlags(command []string) {
	warnConfigFlags(command, true)
}

func warnConfigFlags(command []string, literalOnly bool) {
	for _, file := range ConfigFlags(command) {
		// With --eval, a value with an interpolation or a directive is a
		// template, whose value only a stack knows.
		if literalOnly && (strings.Contains(file, "${") || strings.Contains(file, "%{")) {
			continue
		}
		if file != defaultConfigFile {
			WarnOtherConfigFile("The option --config " + file + " of the command")
		}
	}
}

// WarnOtherConfigFile warns, once per origin, that origin sets another
// Terragrunt configuration file, which Terramate does not read. Terragrunt
// reads a file of that name in each unit, with --all, too.
func WarnOtherConfigFile(origin string) {
	if _, warned := otherConfigWarned.LoadOrStore(origin, struct{}{}); warned {
		return
	}
	printer.Stderr.WarnWithDetails(
		"Terramate only reads Terragrunt configurations named terragrunt.hcl or terragrunt.hcl.json",
		errors.E("%s sets another Terragrunt configuration file. Terramate does not read it, "+
			"so change detection and the dependency flags of list and run miss the modules that it configures "+
			"and the files that they use.", origin),
	)
}

// defaultConfigFile is the default name of a Terragrunt configuration file.
const defaultConfigFile = "terragrunt.hcl"
