// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg_test

import (
	"strings"
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/tg"
)

func TestFeatureFlagsOfTheCommandLine(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		command string
		want    string
	}{
		{command: "terragrunt plan", want: ""},
		{command: "terragrunt plan --feature=a=1 --feature b=2 -feature=c=3", want: "a=1,b=2,c=3"},
		{command: "/usr/local/bin/terragrunt run --terragrunt-feature=a=1 -- plan --feature=b=2", want: "a=1"},
		{command: "terragrunt plan --feature", want: ""},
		{command: "terraform plan --feature=a=1", want: ""},
		{command: "echo terragrunt --feature=a=1", want: ""},
	} {
		got := tg.FeatureFlags(strings.Fields(tc.command))
		assert.EqualStrings(t, tc.want, strings.Join(got, ","), tc.command)
	}
}

func TestConfigFlagsOfTheCommandLine(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		command string
		want    string
	}{
		{command: "terragrunt plan", want: ""},
		{command: "terragrunt --config main.hcl plan", want: "main.hcl"},
		{command: "terragrunt run --config=main.hcl -- plan", want: "main.hcl"},
		{command: "terragrunt plan -config=a.hcl --terragrunt-config b.hcl", want: "a.hcl,b.hcl"},
		{command: "terragrunt run -- plan --config=main.hcl", want: ""},
		{command: "terragrunt plan --config", want: ""},
		{command: "tofu plan --config=main.hcl", want: ""},
	} {
		got := tg.ConfigFlags(strings.Fields(tc.command))
		assert.EqualStrings(t, tc.want, strings.Join(got, ","), tc.command)
	}
}

func TestFeatureArgsOfACommandLineNotKnownYet(t *testing.T) {
	t.Parallel()

	// known takes the value of an argument as known up to "$".
	known := func(arg string) (string, bool) {
		if i := strings.IndexByte(arg, '$'); i >= 0 {
			return arg[:i], false
		}
		return arg, true
	}
	for _, tc := range []struct {
		command string
		want    string
	}{
		{command: "echo ${msg}", want: ""},
		{command: "terraform plan --feature=${f}", want: ""},
		{command: "terragrunt plan -var=a=${a}", want: ""},
		{command: "terragrunt plan", want: ""},
		{command: "terragrunt plan --feature=a=1 -var=a=${a}", want: "terragrunt,--feature=a=1"},
		{command: "terragrunt plan --feature=a=${a} -var=a=${a}", want: "terragrunt,--feature=a=${a}"},
		{command: "terragrunt plan --feature ${f} -var=a=${a}", want: "terragrunt,--feature,${f}"},
		{command: "terragrunt plan -terragrunt-feature=a=${a}", want: "terragrunt,-terragrunt-feature=a=${a}"},
		{command: "terragrunt plan -- --feature=a=${a}", want: ""},
		{command: "terragrunt plan --feature=a=1 -- --feature=b=${b}", want: "terragrunt,--feature=a=1"},
		// An argument that is not known can be an option, with its value
		// in the next argument, or the end of the options.
		{command: "terragrunt plan ${opt} a=1 -var=a=${a}", want: "terragrunt,${opt},a=1"},
		{command: "terragrunt plan --${opt} a=1", want: "terragrunt,--${opt},a=1"},
		{command: "terragrunt plan --f${opt}", want: "terragrunt,--f${opt}"},
		{command: "terragrunt plan --v${opt} a=1", want: ""},
		{command: "terragrunt plan -${sep} --feature=a=1", want: "terragrunt,-${sep},--feature=a=1"},
		// A program that is not known can be Terragrunt.
		{command: "${tg} plan --feature=a=1 -var=a=${a}", want: "${tg},--feature=a=1"},
		{command: "${tg} plan -var=a=${a}", want: ""},
	} {
		got := tg.FeatureArgs(strings.Fields(tc.command), known)
		assert.EqualStrings(t, tc.want, strings.Join(got, ","), tc.command)
	}
}
