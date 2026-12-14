// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg

import (
	"os"
	"runtime"
	"sync"

	"github.com/terramate-io/terramate/tg/internal/extract"
)

// Env is the environment that Terragrunt runs with. A module is loaded once,
// in this environment. Its functions are only called for the values that
// the load needs, so that what they evaluate is only evaluated if Terragrunt
// reads it. An error of one of them is an error of the load. The zero Env is
// the environment of Terramate.
type Env struct {
	// LookupEnv returns the value of the environment variable name, and
	// tells if it is set. If it is nil, the variables are the ones of
	// Terramate.
	LookupEnv func(name string) (string, bool, error)

	// Vars returns the variables that are set in addition to the ones of
	// Terramate, or instead of them. It is only called for the commands of
	// run_cmd, which can read any variable. If it is nil, there are none.
	Vars func() (map[string]string, error)

	// Features are the values of --terragrunt-feature, each a list of
	// KEY=VALUE pairs separated by commas. If there are any, they set the
	// feature flags of Terragrunt, and TG_FEATURE and TERRAGRUNT_FEATURE
	// are not looked up.
	Features []string
}

// CheckFeatureFlags fails if a value of --terragrunt-feature is not a list of
// KEY=VALUE pairs separated by commas, as Terragrunt takes TG_FEATURE.
func CheckFeatureFlags(values []string) error {
	return extract.CheckFeatureFlags(values)
}

// NewEnv returns the environment of Terramate in which the variables that
// vars returns are set in addition to its own, or instead of them. sets
// tells, without calling vars, if vars can set the variable name; if sets is
// nil, vars can set any. vars is called at most once: when a variable that
// sets reports is looked up, or when a command runs. A variable that vars
// does not return has the value of Terramate. Names are compared as the
// operating system does.
func NewEnv(sets func(name string) bool, vars func() (map[string]string, error)) Env {
	vars = sync.OnceValues(vars)
	return Env{
		LookupEnv: func(name string) (string, bool, error) {
			if sets == nil || sets(name) {
				vars, err := vars()
				if err != nil {
					return "", false, err
				}
				if val, ok := extract.LookupVar(vars, name, runtime.GOOS == "windows"); ok {
					return val, true, nil
				}
			}
			val, ok := os.LookupEnv(name)
			return val, ok, nil
		},
		Vars: vars,
	}
}
