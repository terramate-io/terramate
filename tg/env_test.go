// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg_test

import (
	"strings"
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/tg"
)

// testEnv is an environment of Terragrunt that a test sets: the variables
// that are set in addition to the ones of the process, or instead of them,
// and the values of --terragrunt-feature.
type testEnv struct {
	Vars     map[string]string
	Features []string
}

// tg returns the environment as tg.Env.
func (env testEnv) tg() tg.Env {
	e := tg.NewEnv(nil, func() (map[string]string, error) {
		return env.Vars, nil
	})
	e.Features = env.Features
	return e
}

func TestNewEnvOnlyEvaluatesTheVariablesThatItSets(t *testing.T) {
	t.Setenv("TM_TEST_TG_ENV_PROCESS", "process")

	calls := 0
	env := tg.NewEnv(
		func(name string) bool { return name == "TM_TEST_TG_ENV_SET" },
		func() (map[string]string, error) {
			calls++
			return map[string]string{"TM_TEST_TG_ENV_SET": "set"}, nil
		},
	)

	val, ok, err := env.LookupEnv("TM_TEST_TG_ENV_PROCESS")
	assert.NoError(t, err)
	assert.IsTrue(t, ok, "the variable of the process is set")
	assert.EqualStrings(t, "process", val)
	assert.EqualInts(t, 0, calls, "a variable that is not set is looked up without evaluating the variables")

	for i := 0; i < 2; i++ {
		val, ok, err = env.LookupEnv("TM_TEST_TG_ENV_SET")
		assert.NoError(t, err)
		assert.IsTrue(t, ok, "the variable is set")
		assert.EqualStrings(t, "set", val)
	}
	vars, err := env.Vars()
	assert.NoError(t, err)
	assert.EqualStrings(t, "set", vars["TM_TEST_TG_ENV_SET"])
	assert.EqualInts(t, 1, calls, "the variables are evaluated once")
}

func TestNewEnvKeepsTheVariableOfTheProcessThatItDoesNotReturn(t *testing.T) {
	t.Setenv("TM_TEST_TG_ENV_UNSET", "process")

	// run.env can set a variable to null or unset, which keeps the value
	// of the process.
	env := tg.NewEnv(
		func(string) bool { return true },
		func() (map[string]string, error) { return map[string]string{}, nil },
	)
	val, ok, err := env.LookupEnv("TM_TEST_TG_ENV_UNSET")
	assert.NoError(t, err)
	assert.IsTrue(t, ok, "the variable of the process is set")
	assert.EqualStrings(t, "process", val)
}

func TestNewEnvFailsWithTheErrorOfTheVariables(t *testing.T) {
	t.Parallel()

	env := tg.NewEnv(nil, func() (map[string]string, error) {
		return nil, errors.E("run.env fails")
	})
	_, _, err := env.LookupEnv("ANY")
	assert.IsTrue(t, err != nil && err.Error() == "run.env fails", "want the error of the variables, got %v", err)
}

// The values of --terragrunt-feature are lists of KEY=VALUE pairs separated
// by commas, which Terragrunt takes in TG_FEATURE: an empty pair is skipped,
// and a pair has exactly one "=".
func TestCheckFeatureFlags(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		values  []string
		wantErr string
	}{
		{values: nil},
		{values: []string{""}},
		{values: []string{"a=1, b=2"}},
		{values: []string{"a=1,a=3"}},
		{values: []string{"a=1,", "b="}},
		{values: []string{"v=a=b"}, wantErr: `--terragrunt-feature is not a list of KEY=VALUE pairs: "v=a=b" is not a KEY=VALUE pair`},
		{values: []string{"v=a,b"}, wantErr: `--terragrunt-feature is not a list of KEY=VALUE pairs: "b" is not a KEY=VALUE pair`},
		{values: []string{"a=1", "v"}, wantErr: `"v" is not a KEY=VALUE pair`},
		{values: []string{"a=1, ,b=2"}, wantErr: `" " is not a KEY=VALUE pair`},
	} {
		err := tg.CheckFeatureFlags(tc.values)
		if tc.wantErr == "" {
			assert.NoError(t, err, "values %q", tc.values)
			continue
		}
		assert.IsTrue(t, err != nil && strings.Contains(err.Error(), tc.wantErr),
			"values %q: want an error telling %q, got %v", tc.values, tc.wantErr, err)
	}
}
