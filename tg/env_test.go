// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg_test

import (
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/tg"
)

// testEnv is an environment of Terragrunt that a test sets: the variables
// that are set in addition to the ones of the process, or instead of them,
// and the feature flags of the command line.
type testEnv struct {
	Vars     map[string]string
	Features []string
}

// tg returns the environment as tg.Env.
func (env testEnv) tg() tg.Env {
	e := tg.NewEnv(nil, func() (map[string]string, error) {
		return env.Vars, nil
	})
	if env.Features != nil {
		e.Features = func() ([]string, error) {
			return env.Features, nil
		}
	}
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
