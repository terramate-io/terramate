// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg

import (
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
