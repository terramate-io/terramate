// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package config

// TerragruntModulesLoaded tells if the Terragrunt modules were loaded.
func (root *Root) TerragruntModulesLoaded() bool {
	root.tgmu.RLock()
	defer root.tgmu.RUnlock()
	return root.tgTransientErrs != nil
}
