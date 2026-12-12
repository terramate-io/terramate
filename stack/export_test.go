// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package stack

import "github.com/terramate-io/terramate/tf"

// SetParseModules replaces the function used to parse module calls and
// returns a function that restores it. Tests calling it must not be parallel.
func SetParseModules(parse func(path string) ([]tf.Module, error)) (restore func()) {
	old := parseModules
	parseModules = parse
	return func() { parseModules = old }
}
