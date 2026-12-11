// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/madlambda/spells/assert"
)

func TestCommandPathLooksUpTheNameInThePathOfTheEnvironment(t *testing.T) {
	t.Parallel()

	bin := t.TempDir()
	write := func(name string, mode os.FileMode) {
		assert.NoError(t, os.WriteFile(filepath.Join(bin, name), nil, mode))
	}
	write("tool", 0o700)
	write("data", 0o600)
	write("tool.cmd", 0o600)
	write("plain.bat", 0o600)

	// The tests run in the directory of the package.
	wd, err := os.Getwd()
	assert.NoError(t, err)
	relBin, err := filepath.Rel(wd, bin)
	assert.NoError(t, err)
	withDir := "." + string(filepath.Separator) + "tool"

	for _, tc := range []struct {
		name    string
		windows bool
		command string
		vars    map[string]string
		want    string
		wantErr error
	}{
		{
			name:    "no PATH in the environment",
			command: "tool",
			want:    "tool",
		},
		{
			name:    "no PATH in the environment, on Windows",
			windows: true,
			command: "tool",
			want:    "tool",
		},
		{
			name:    "name with a directory",
			command: withDir,
			vars:    map[string]string{"PATH": bin},
			want:    withDir,
		},
		{
			name:    "program in the PATH",
			command: "tool",
			vars:    map[string]string{"PATH": bin},
			want:    filepath.Join(bin, "tool"),
		},
		{
			name:    "file that may not be executed",
			command: "data",
			vars:    map[string]string{"PATH": bin},
			wantErr: exec.ErrNotFound,
		},
		{
			name:    "program not in the PATH",
			command: "other",
			vars:    map[string]string{"PATH": bin},
			wantErr: exec.ErrNotFound,
		},
		{
			name:    "program in a relative directory of the PATH",
			command: "tool",
			vars:    map[string]string{"PATH": relBin},
			wantErr: exec.ErrDot,
		},
		{
			name:    "program with an extension of PATHEXT, on Windows",
			windows: true,
			command: "tool",
			vars:    map[string]string{"Path": bin, "PATHEXT": ".EXE;.CMD"},
			want:    filepath.Join(bin, "tool.cmd"),
		},
		{
			name:    "program with no extension of PATHEXT, on Windows",
			windows: true,
			command: "tool",
			vars:    map[string]string{"Path": bin, "PATHEXT": ".EXE"},
			wantErr: exec.ErrNotFound,
		},
		{
			name:    "program named with its extension, on Windows",
			windows: true,
			command: "plain.bat",
			vars:    map[string]string{"PATH": bin, "PATHEXT": ".EXE"},
			want:    filepath.Join(bin, "plain.bat"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if !tc.windows && runtime.GOOS == "windows" {
				t.Skip("Windows has no permission to execute a file")
			}
			got, err := commandPath(tc.command, tc.vars, tc.windows)
			if tc.wantErr != nil {
				assert.IsTrue(t, errors.Is(err, tc.wantErr), "got error %v, want %v", err, tc.wantErr)
				return
			}
			assert.NoError(t, err)
			assert.EqualStrings(t, tc.want, got)
		})
	}
}
