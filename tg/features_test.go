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
		// The shims that Windows runs as Terragrunt, in any case.
		{command: "terragrunt.exe plan --feature=a=1", want: "a=1"},
		{command: "C:/tools/terragrunt.cmd plan --feature=a=1", want: "a=1"},
		{command: "Terragrunt.BAT plan --feature=a=1", want: "a=1"},
		{command: "terragrunt.Com plan --feature=a=1", want: "a=1"},
		{command: "terragrunt.ps1 plan --feature=a=1", want: ""},
		{command: "terragrunt.cmd.txt plan --feature=a=1", want: ""},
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
		{command: "terragrunt.cmd --config main.hcl plan", want: "main.hcl"},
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
		// The next argument is the value of the argument not known, or an
		// argument of its own, so it is kept for both.
		{command: "terragrunt ${action} --feature env=qa", want: "terragrunt,${action},--feature,env=qa"},
		{command: "terragrunt ${action} --feature=a=1 --feature b=2", want: "terragrunt,${action},--feature=a=1,--feature,b=2"},
		{command: "terragrunt ${a} ${b} --feature c=1", want: "terragrunt,${a},${b},--feature,c=1"},
		{command: "terragrunt ${opt} -- --feature=a=1", want: "terragrunt,${opt},--,--feature=a=1"},
		{command: "terragrunt ${opt} -var=x --feature=a=1", want: "terragrunt,${opt},-var=x,--feature=a=1"},
		{command: "terragrunt ${opt} plan -- --feature=a=1", want: "terragrunt,${opt},plan"},
		// A program that is not known can be Terragrunt.
		{command: "${tg} plan --feature=a=1 -var=a=${a}", want: "${tg},--feature=a=1"},
		{command: "${tg} plan -var=a=${a}", want: ""},
		{command: "terragrunt.bat plan --feature=a=${a}", want: "terragrunt.bat,--feature=a=${a}"},
	} {
		got := tg.FeatureArgs(strings.Fields(tc.command), known)
		assert.EqualStrings(t, tc.want, strings.Join(got, ","), tc.command)
	}
}

func TestFeatureArgsGiveTheFlagsOfTheWholeCommandLine(t *testing.T) {
	t.Parallel()

	known := func(arg string) (string, bool) {
		if i := strings.IndexByte(arg, '$'); i >= 0 {
			return arg[:i], false
		}
		return arg, true
	}
	// The values that ${x} and ${y} can take, among them the options
	// that take a value, and the end of the options.
	values := []string{"plan", "--feature", "--feature=v=0", "-var", "--", "--config"}
	for _, command := range []string{
		"terragrunt ${x} --feature env=qa",
		"terragrunt ${x} ${y} --feature env=qa",
		"terragrunt ${x} -- --feature env=qa",
		"terragrunt ${x} --feature -- --feature=b=2",
		"terragrunt plan ${x} a=1 --feature=b=2 ${y} c=3",
		"terragrunt --feature ${x} ${y} --feature d=4",
		"terragrunt ${x} -var=a=${y} --feature e=5",
	} {
		for _, x := range values {
			for _, y := range values {
				eval := func(args []string) []string {
					out := make([]string, len(args))
					for i, arg := range args {
						out[i] = strings.NewReplacer("${x}", x, "${y}", y).Replace(arg)
					}
					return out
				}
				args := strings.Fields(command)
				want := tg.FeatureFlags(eval(args))
				got := tg.FeatureFlags(eval(tg.FeatureArgs(args, known)))
				assert.EqualStrings(t, strings.Join(want, ","), strings.Join(got, ","),
					"%s with x=%s y=%s", command, x, y)
			}
		}
	}
}
