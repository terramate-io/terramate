// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"testing"

	"github.com/madlambda/spells/assert"
)

func TestLookupVarFoldsNamesOnWindows(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		vars   map[string]string
		lookup string
		fold   bool
		want   string
		found  bool
	}{
		{
			name:   "same name",
			vars:   map[string]string{"PATH": "/usr/bin"},
			lookup: "PATH",
			want:   "/usr/bin",
			found:  true,
		},
		{
			name:   "name in another case",
			vars:   map[string]string{"PATH": "/usr/bin"},
			lookup: "Path",
		},
		{
			name:   "name in another case, folded",
			vars:   map[string]string{"PATH": "/usr/bin"},
			lookup: "Path",
			fold:   true,
			want:   "/usr/bin",
			found:  true,
		},
		{
			name:   "names that differ only by case, folded",
			vars:   map[string]string{"PATH": "/usr/bin", "Path": "/bin"},
			lookup: "PATH",
			fold:   true,
			want:   "/bin",
			found:  true,
		},
		{
			name:   "other name, folded",
			vars:   map[string]string{"PATH": "/usr/bin"},
			lookup: "HOME",
			fold:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, found := lookupVar(tc.vars, tc.lookup, tc.fold)
			assert.EqualStrings(t, tc.want, got)
			assert.IsTrue(t, found == tc.found, "found = %t, want %t", found, tc.found)
		})
	}
}
