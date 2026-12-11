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
