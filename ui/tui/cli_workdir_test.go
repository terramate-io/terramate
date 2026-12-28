// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tui

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/madlambda/spells/assert"
)

// A working directory reached through a symbolic link continues as its real
// path. On macOS the temporary directories are reached through one (/var is
// a link to /private/var), and the paths that git and the configuration give
// are real paths: compared with the linked one, they would not match.
func TestWorkingDirectoryThroughASymbolicLinkIsItsRealPath(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("creating symbolic links needs privileges on Windows")
	}

	tmp, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	dir := filepath.Join(tmp, "dir")
	assert.NoError(t, os.Mkdir(dir, 0o700))
	link := filepath.Join(tmp, "link")
	assert.NoError(t, os.Symlink(dir, link))

	c := &CLI{}
	c.state.wd = link
	assert.NoError(t, c.setWorkingDirectory(&FlagSpec{}))
	assert.EqualStrings(t, dir, c.state.wd)
}
