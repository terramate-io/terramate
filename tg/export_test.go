// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg

// The extractor is not used by LoadModule and ScanModules yet. The tests run
// it through these functions.
var (
	LoadModuleWithExtractor  = loadModuleWithExtractor
	ScanModulesWithExtractor = scanModulesWithExtractor
	LoadModuleWithEnv        = loadModuleWithEnv
)
