// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

// Package extract reads the facts that Terramate needs from Terragrunt
// configurations, without the Terragrunt library.
//
// The facts are: whether a configuration is a module, the source of the
// module, the modules it depends on, and the files it includes and reads.
// Everything else in a configuration is ignored, so a construct that one
// Terragrunt version accepts and another rejects does not matter, unless one
// of the facts depends on it.
//
// Expressions are evaluated only when a fact needs them. An expression that
// cannot be evaluated (for example because it uses the outputs of a
// dependency) is an unknown value, and is an error only when a fact depends
// on it.
package extract
