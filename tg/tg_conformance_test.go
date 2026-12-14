// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/hashicorp/go-version"
	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/test/sandbox"
	"github.com/terramate-io/terramate/tf"
	"github.com/terramate-io/terramate/tg"
)

const (
	// terragruntBinariesEnv is the directory with the Terragrunt binaries of
	// the conformance suite, as hack/install-terragrunt-versions.sh installs
	// them.
	terragruntBinariesEnv = "TM_TEST_TERRAGRUNT_BINARIES"

	// terragruntRequiredEnv makes the conformance suite fail, instead of
	// skip, when it cannot run.
	terragruntRequiredEnv = "TM_TEST_TERRAGRUNT_REQUIRED"

	// terragruntVersionsFile lists the Terragrunt versions that the extractor
	// is verified against.
	terragruntVersionsFile = "testdata/conformance/terragrunt-versions.txt"

	// terragruntReportsReads is the first Terragrunt version whose find
	// command reports the files that a unit reads.
	terragruntReportsReads = "0.91.3"

	terragruntTimeout = 2 * time.Minute
)

// conformanceFixture is a project that is given to the extractor and to
// Terragrunt, to compare what they say about it.
type conformanceFixture struct {
	name   string
	layout []string

	// since is the first of the verified Terragrunt versions that evaluates
	// the fixture. It is empty if all versions do.
	since string

	// reads are files that Terragrunt must report as read, in the versions
	// that report reads. They make sure that the comparison of the reads
	// compares something.
	reads []string

	// fails tells that Terragrunt fails to render each unit of the fixture,
	// so the extractor must fail to load it.
	fails bool

	// failsIn are the versions that fail to render each unit of the
	// fixture, while the other versions render them. The extractor must
	// load the units, as the versions that render them do, so that a
	// project that works with one version works with Terramate.
	failsIn []string

	// env is the environment and the feature flags of the command line
	// that Terragrunt and the extractor run with.
	env tg.Env
}

// TestExtractorConformsToTerragrunt compares the facts of the extractor with
// the facts that Terragrunt reports, for each Terragrunt version that the
// extractor is verified against.
//
// Terragrunt reports the source, the dependencies and the var files of a
// unit with its render command, and the files that a unit reads with its
// find command. The dependencies are not taken from the find command, because
// before Terragrunt 1.0.0 it also lists the disabled dependencies.
func TestExtractorConformsToTerragrunt(t *testing.T) {
	t.Parallel()
	for _, ver := range terragruntVersions(t) {
		t.Run("terragrunt "+ver, func(t *testing.T) {
			t.Parallel()
			terragrunt := terragruntBinary(t, ver)
			for _, fixture := range conformanceFixtures(t) {
				if fixture.since != "" && olderThan(t, ver, fixture.since) {
					continue
				}
				t.Run(fixture.name, func(t *testing.T) {
					t.Parallel()
					s := sandbox.New(t)
					s.BuildTree(fixture.layout)
					compareWithTerragrunt(t, terragrunt, ver, s.RootDir(), fixture)
				})
			}
		})
	}
}

func conformanceFixtures(t *testing.T) []conformanceFixture {
	return []conformanceFixture{
		{
			name: "units with and without a source",
			layout: []string{
				`f:modules/local/main.tf:# a module`,
				`f:remote/terragrunt.hcl:` + prjSource,
				`f:local/terragrunt.hcl:terraform {
  source = "../modules/local"
}
`,
				`f:absolute/terragrunt.hcl:terraform {
  source = "${get_terragrunt_dir()}/../modules/local"
}
`,
				`f:no-terraform-block/terragrunt.hcl:locals {
  name = "prj"
}
`,
				`f:no-source/terragrunt.hcl:terraform {
  extra_arguments "lock" {
    commands  = ["plan"]
    arguments = ["-lock=false"]
  }
}
`,
			},
		},
		{
			name: "dependency blocks and dependencies",
			layout: []string{
				`f:app/terragrunt.hcl:` + prjSource + `
locals {
  with_queue = true
  with_mail  = false
}

dependency "vpc" {
  config_path  = "../vpc"
  skip_outputs = true

  mock_outputs = {
    id = "mock"
  }
}

dependency "cache" {
  config_path = "../cache"
  enabled     = false
}

dependency "queue" {
  config_path  = "${get_terragrunt_dir()}/../queue"
  enabled      = local.with_queue
  skip_outputs = true
}

dependency "mail" {
  config_path  = "../mail"
  enabled      = local.with_mail
  skip_outputs = true
}

dependencies {
  paths = ["../db", "../vpc", "${get_terragrunt_dir()}/../dns"]
}

inputs = {
  vpc_id = dependency.vpc.outputs.id
}
`,
				`f:vpc/terragrunt.hcl:` + prjSource,
				`f:cache/terragrunt.hcl:` + prjSource,
				`f:queue/terragrunt.hcl:` + prjSource,
				`f:mail/terragrunt.hcl:` + prjSource,
				`f:db/terragrunt.hcl:` + prjSource,
				`f:dns/terragrunt.hcl:` + prjSource,
			},
		},
		{
			name: "include with the path functions",
			layout: []string{
				`f:root.hcl:locals {
  region = "eu-central-1"
}

terraform {
  source = "https://some.etc/${path_relative_to_include()}"
}

dependency "vpc" {
  config_path  = "${get_parent_terragrunt_dir()}/vpc"
  skip_outputs = true
}

dependencies {
  paths = [
    "${get_parent_terragrunt_dir()}/shared",
    "${get_terragrunt_dir()}/${path_relative_from_include()}/network",
    "${get_original_terragrunt_dir()}/../sibling",
  ]
}

inputs = {
  region = local.region
}
`,
				`f:envs/dev/app/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

dependency "db" {
  config_path  = "../db"
  skip_outputs = true
}
`,
				`f:envs/dev/db/terragrunt.hcl:` + prjSource,
				`f:envs/dev/sibling/terragrunt.hcl:` + prjSource,
				`f:vpc/terragrunt.hcl:` + prjSource,
				`f:shared/terragrunt.hcl:` + prjSource,
				`f:network/terragrunt.hcl:` + prjSource,
			},
		},
		{
			name: "include with shallow merge",
			layout: []string{
				`f:root.hcl:terraform {
  source = "https://some.etc/root"

  extra_arguments "root" {
    commands           = ["plan"]
    required_var_files = ["${get_parent_terragrunt_dir()}/root.tfvars"]
  }

  extra_arguments "common" {
    commands           = ["plan"]
    required_var_files = ["${get_parent_terragrunt_dir()}/common.tfvars"]
  }
}

dependency "vpc" {
  config_path  = "../vpc"
  skip_outputs = true
}

dependency "db" {
  config_path  = "../db"
  skip_outputs = true
}

dependencies {
  paths = ["../shared"]
}
`,
				`f:app/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  extra_arguments "common" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/app.tfvars"]
  }
}

dependency "vpc" {
  config_path  = "../network"
  skip_outputs = true
}

dependencies {
  paths = ["../cache"]
}
`,
				`f:keeps/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "https://some.etc/keeps"
}
`,
				`f:vpc/terragrunt.hcl:` + prjSource,
				`f:network/terragrunt.hcl:` + prjSource,
				`f:db/terragrunt.hcl:` + prjSource,
				`f:shared/terragrunt.hcl:` + prjSource,
				`f:cache/terragrunt.hcl:` + prjSource,
			},
		},
		{
			name: "exposed include with deep merge",
			layout: []string{
				`f:root.hcl:locals {
  module = "app"
}

terraform {
  source = "https://some.etc/root"

  extra_arguments "common" {
    commands           = ["plan"]
    required_var_files = ["${get_parent_terragrunt_dir()}/common.tfvars"]
  }
}

dependency "vpc" {
  config_path = "${get_parent_terragrunt_dir()}/vpc"
  enabled     = false
}

dependency "db" {
  config_path  = "${get_parent_terragrunt_dir()}/db"
  skip_outputs = true
}

dependencies {
  paths = ["${get_parent_terragrunt_dir()}/shared"]
}
`,
				`f:app/terragrunt.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  expose         = true
  merge_strategy = "deep"
}

terraform {
  source = "https://some.etc/${include.root.locals.module}"

  extra_arguments "common" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/app.tfvars"]
  }
}

dependency "vpc" {
  config_path  = "../network"
  skip_outputs = true
}

dependencies {
  paths = ["../cache"]
}
`,
				`f:vpc/terragrunt.hcl:` + prjSource,
				`f:network/terragrunt.hcl:` + prjSource,
				`f:db/terragrunt.hcl:` + prjSource,
				`f:shared/terragrunt.hcl:` + prjSource,
				`f:cache/terragrunt.hcl:` + prjSource,
			},
		},
		{
			name: "several includes",
			layout: []string{
				`f:first.hcl:terraform {
  source = "https://some.etc/first"
}

dependency "vpc" {
  config_path  = "../vpc"
  skip_outputs = true
}

dependencies {
  paths = ["../shared"]
}
`,
				`f:second.hcl:terraform {
  source = "https://some.etc/second"
}

dependency "vpc" {
  config_path  = "../network"
  skip_outputs = true
}

dependencies {
  paths = ["../cache"]
}
`,
				`f:ignored.hcl:terraform {
  source = "https://some.etc/ignored"
}

dependencies {
  paths = ["../ignored"]
}
`,
				`f:app/terragrunt.hcl:include "first" {
  path = "../first.hcl"
}

include "second" {
  path = "${get_terragrunt_dir()}/../second.hcl"
}

include "ignored" {
  path           = "../ignored.hcl"
  merge_strategy = "no_merge"
}
`,
				`f:deep/terragrunt.hcl:include "first" {
  path           = "../first.hcl"
  merge_strategy = "deep"
}

include "second" {
  path           = "../second.hcl"
  merge_strategy = "deep"
}
`,
				`f:vpc/terragrunt.hcl:` + prjSource,
				`f:network/terragrunt.hcl:` + prjSource,
				`f:shared/terragrunt.hcl:` + prjSource,
				`f:cache/terragrunt.hcl:` + prjSource,
				`f:ignored/terragrunt.hcl:` + prjSource,
			},
		},
		{
			name: "include without label",
			layout: []string{
				`f:terragrunt.hcl:locals {
  team = "platform"
}

dependencies {
  paths = ["${get_parent_terragrunt_dir()}/shared"]
}
`,
				`f:svc/api/terragrunt.hcl:include {
  path = find_in_parent_folders()
}

terraform {
  source = "https://some.etc/${path_relative_to_include()}"
}
`,
				`f:shared/terragrunt.hcl:` + prjSource,
			},
		},
		{
			name: "var files",
			layout: []string{
				`f:common.tfvars:hello = "world"`,
				`f:app/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = get_terraform_commands_that_need_vars()
    required_var_files = [find_in_parent_folders("common.tfvars")]
    optional_var_files = ["${get_terragrunt_dir()}/optional.tfvars", "relative.tfvars"]
    arguments          = ["-var-file=${get_terragrunt_dir()}/../argument.tfvars", "-lock=false", "-var", "name=value"]
  }

  extra_arguments "more" {
    commands  = ["apply"]
    arguments = ["-var-file=more.tfvars"]
  }
}
`,
			},
		},
		{
			name: "files read",
			layout: []string{
				`f:data.txt:data`,
				`f:env.hcl:locals {
  env  = "dev"
  data = file("data.txt")
}
`,
				`f:region.hcl:locals {
  region = "eu-central-1"
}
`,
				`f:app/tpl.tftpl:hello ${name}`,
				`f:app/encoded.bin:content`,
				`f:app/vars.tfvars:name = "prj"`,
				`f:app/marked.txt:content`,
				`f:app/terragrunt.hcl:locals {
  env      = read_terragrunt_config(find_in_parent_folders("env.hcl"))
  region   = read_terragrunt_config("../region.hcl")
  fallback = read_terragrunt_config("../missing.hcl", { locals = { name = "fallback" } })
  rendered = templatefile("tpl.tftpl", { name = "world" })
  encoded  = filebase64("${get_terragrunt_dir()}/encoded.bin")
  exists   = fileexists("${get_terragrunt_dir()}/maybe.txt")
  vars     = jsondecode(read_tfvars_file("vars.tfvars"))
  marked   = mark_as_read("${get_terragrunt_dir()}/marked.txt")
  docs     = [for name in ["tpl", "encoded"] : fileexists("${name}.txt")]
}

terraform {
  source = "https://some.etc/${local.env.locals.env}/${local.region.locals.region}/${local.fallback.locals.name}/${local.vars.name}"
}
`,
			},
			reads: []string{"/env.hcl", "/region.hcl"},
		},
		{
			name:  "glob marked as read",
			since: "1.2.4",
			layout: []string{
				`f:config/app/a.yaml:a: 1`,
				`f:config/db/b.yaml:b: 2`,
				`f:app/terragrunt.hcl:` + prjSource + `
locals {
  files = mark_glob_as_read("${get_terragrunt_dir()}/../config/**/*.yaml")
}
`,
			},
			reads: []string{"/config/app/a.yaml", "/config/db/b.yaml"},
		},
		{
			// Terragrunt merges the feature flags of included files since
			// 1.2.
			name: "feature flags of included files",
			layout: []string{
				`f:root.hcl:feature "module" {
  default = "other"
}

feature "config" {
  default = "app.hcl"
}
`,
				`f:config/app.hcl:locals {
  name = "app"
}
`,
				`f:units/app/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

feature "module" {
  default = "prj"
}

locals {
  config = read_terragrunt_config("${get_repo_root()}/config/${feature.config.value}")
}

terraform {
  source = "https://some.etc/${feature.module.value}/${local.config.locals.name}"
}
`,
			},
			since: "1.2.4",
			reads: []string{"/config/app.hcl"},
		},
		{
			// Terragrunt 0.91.3 and earlier evaluate the variable feature
			// of every file with the feature flags of the unit over the
			// file's own. Later versions evaluate it with the flags of the
			// file. The extractor tracks the var files of both.
			name: "feature flags of the unit in included and read files",
			layout: []string{
				`f:x-a.tfvars:`,
				`f:x-b.tfvars:`,
				`f:x-c.tfvars:`,
				`f:x-d.tfvars:`,
				`f:x-u.tfvars:`,
				`f:x-none.tfvars:`,
				`f:root.hcl:feature "x" {
  default = "a"
}

locals {
  x = feature.x.value
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-${feature.x.value}.tfvars"]
  }
}
`,
				`f:no-flag.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-${try(feature.x.value, "none")}.tfvars"]
  }
}
`,
				`f:units/shallow/terragrunt.hcl:include "root" {
  path = "../../root.hcl"
}

feature "x" {
  default = "b"
}
`,
				`f:units/include-only/terragrunt.hcl:include "root" {
  path = "../../root.hcl"
}
`,
				`f:units/unit-only/terragrunt.hcl:include "root" {
  path = "../../no-flag.hcl"
}

feature "x" {
  default = "b"
}
`,
				`f:units/exposed/terragrunt.hcl:include "root" {
  path           = "../../root.hcl"
  expose         = true
  merge_strategy = "no_merge"
}

feature "x" {
  default = "b"
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-${include.root.locals.x}.tfvars"]
  }
}
`,
				`f:units/read/other.hcl:feature "x" {
  default = "b"
}

locals {
  x = feature.x.value
}
`,
				`f:units/read/terragrunt.hcl:locals {
  other = read_terragrunt_config("other.hcl")
}

feature "x" {
  default = "u"
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-${local.other.locals.x}.tfvars"]
  }
}
`,
			},
		},
		{
			// The feature flags of the unit that Terragrunt 0.91.3 and
			// earlier take for the other files are the ones of the unit
			// with the ones of the files that it merges: its own win, and
			// the ones of a later include win over the ones of an earlier
			// one. The ones of an include that is not merged do not count.
			name: "feature flags that the unit merges in included and read files",
			layout: []string{
				`f:x-a.tfvars:`,
				`f:x-b.tfvars:`,
				`f:x-u.tfvars:`,
				`f:x-v.tfvars:`,
				`f:x-none.tfvars:`,
				`f:flags.hcl:feature "x" {
  default = "u"
}
`,
				`f:root.hcl:feature "x" {
  default = "a"
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-${feature.x.value}.tfvars"]
  }
}
`,
				`f:no-flag.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-${try(feature.x.value, "none")}.tfvars"]
  }
}
`,
				`f:other.hcl:feature "x" {
  default = "b"
}

locals {
  x = feature.x.value
}
`,
				`f:units/second-include/terragrunt.hcl:include "flags" {
  path = "../../flags.hcl"
}

include "root" {
  path = "../../no-flag.hcl"
}
`,
				`f:units/first-include/terragrunt.hcl:include "root" {
  path = "../../no-flag.hcl"
}

include "flags" {
  path = "../../flags.hcl"
}
`,
				`f:units/later-include-wins/terragrunt.hcl:include "root" {
  path = "../../root.hcl"
}

include "flags" {
  path = "../../flags.hcl"
}
`,
				`f:units/own-wins/terragrunt.hcl:include "flags" {
  path = "../../flags.hcl"
}

include "root" {
  path = "../../root.hcl"
}

feature "x" {
  default = "v"
}
`,
				`f:units/read/terragrunt.hcl:include "flags" {
  path = "../../flags.hcl"
}

locals {
  other = read_terragrunt_config("../../other.hcl")
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-${local.other.locals.x}.tfvars"]
  }
}
`,
				`f:units/deep-read/terragrunt.hcl:include "flags" {
  path           = "../../flags.hcl"
  merge_strategy = "deep"
}

locals {
  other = read_terragrunt_config("../../other.hcl")
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-${local.other.locals.x}.tfvars"]
  }
}
`,
				`f:units/not-merged/terragrunt.hcl:include "flags" {
  path           = "../../flags.hcl"
  merge_strategy = "no_merge"
}

locals {
  other = read_terragrunt_config("../../other.hcl")
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-${local.other.locals.x}.tfvars"]
  }
}
`,
			},
		},
		{
			// Terragrunt 0.91.3 and earlier take the feature flags of the
			// unit from a first parse of it, so a file that an include
			// block reads has the flags of the includes that follow too.
			name: "feature flags that the unit merges in a file that an include block reads",
			layout: []string{
				`f:x-b.tfvars:`,
				`f:x-u.tfvars:`,
				`f:flags.hcl:feature "x" {
  default = "u"
}
`,
				`f:path.hcl:feature "x" {
  default = "b"
}

locals {
  path = "${get_repo_root()}/root-${feature.x.value}.hcl"
}
`,
				`f:root-b.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-b.tfvars"]
  }
}
`,
				`f:root-u.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-u.tfvars"]
  }
}
`,
				`f:units/flags-first/terragrunt.hcl:include "flags" {
  path = "../../flags.hcl"
}

include "root" {
  path = read_terragrunt_config("../../path.hcl").locals.path
}
`,
				`f:units/flags-last/terragrunt.hcl:include "root" {
  path = read_terragrunt_config("../../path.hcl").locals.path
}

include "flags" {
  path = "../../flags.hcl"
}
`,
			},
		},
		{
			// Terragrunt 0.82.0 first parses the unit with the feature
			// flags of TG_FEATURE and of the command line, later versions
			// with the ones of the command line only, so a file that an
			// include block reads can select another include, whose
			// feature flags the unit then has for the files that it reads.
			name: "feature flags that the unit merges with TG_FEATURE and the command line",
			env: tg.Env{
				Vars:     map[string]string{"TG_FEATURE": "x=c"},
				Features: []string{"z=1"},
			},
			layout: []string{
				`f:x-b.tfvars:`,
				`f:x-c.tfvars:`,
				`f:x-o.tfvars:`,
				`f:path.hcl:feature "x" {
  default = "b"
}

locals {
  path = "${get_repo_root()}/root-${feature.x.value}.hcl"
}
`,
				`f:root-b.hcl:feature "y" {
  default = "b"
}
`,
				`f:root-c.hcl:feature "y" {
  default = "c"
}
`,
				`f:other.hcl:feature "y" {
  default = "o"
}

locals {
  y = feature.y.value
}
`,
				`f:units/app/terragrunt.hcl:include "root" {
  path = read_terragrunt_config("../../path.hcl").locals.path
}

locals {
  other = read_terragrunt_config("../../other.hcl")
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-${local.other.locals.y}.tfvars"]
  }
}
`,
			},
		},
		{
			// Terragrunt before 1.2.4 panics or fails on an include that
			// deep merges a feature flag of the unit. Terragrunt 1.2.4
			// evaluates the included file with its own feature flags.
			name: "feature flags of the unit in a deep merged included file",
			layout: []string{
				`f:x-a.tfvars:`,
				`f:x-b.tfvars:`,
				`f:root.hcl:feature "x" {
  default = "a"
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-${feature.x.value}.tfvars"]
  }
}
`,
				`f:units/deep/terragrunt.hcl:include "root" {
  path           = "../../root.hcl"
  merge_strategy = "deep"
}

feature "x" {
  default = "b"
}
`,
			},
			failsIn: []string{"0.82.0", "0.88.0", "0.91.3", "1.0.0"},
		},
		{
			// Terragrunt 0.82.0 merges the feature flags of --feature into
			// the ones of TG_FEATURE, later versions take only the ones of
			// --feature, and versions up to 0.91.3 evaluate an included
			// file with the feature flags of the unit.
			name: "feature flags of the unit, TG_FEATURE and the command line in an included file",
			env: tg.Env{
				Vars:     map[string]string{"TG_FEATURE": "x=c"},
				Features: []string{"y=d"},
			},
			layout: []string{
				`f:x-a-d.tfvars:`,
				`f:x-b-d.tfvars:`,
				`f:x-c-d.tfvars:`,
				`f:root.hcl:feature "x" {
  default = "a"
}

feature "y" {
  default = "a"
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/../../x-${feature.x.value}-${feature.y.value}.tfvars"]
  }
}
`,
				`f:units/app/terragrunt.hcl:include "root" {
  path = "../../root.hcl"
}

feature "x" {
  default = "b"
}
`,
			},
		},
		{
			name: "feature flags of an included file that is not merged",
			layout: []string{
				`f:root.hcl:feature "module" {
  default = "other"
}
`,
				`f:units/app/terragrunt.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "no_merge"
}

terraform {
  source = "https://some.etc/${try(feature.module.value, "prj")}"
}
`,
			},
		},
		{
			name: "extra_arguments that override the ones of a deep merged include",
			layout: []string{
				`f:parent.tfvars:a = 1`,
				`f:app/child.tfvars:b = 2`,
				`f:root.hcl:terraform {
  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_parent_terragrunt_dir()}/parent.tfvars"]
  }
}
`,
				`f:app/terragrunt.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["${get_terragrunt_dir()}/child.tfvars"]
  }
}
`,
			},
		},
		{
			name: "template that reads a file",
			layout: []string{
				`f:units/app/tpl.tftpl:${name}-${trimspace(file("data.txt"))}`,
				`f:units/app/data.txt:data`,
				`f:units/app/terragrunt.hcl:terraform {
  source = "https://some.etc/${templatefile("tpl.tftpl", { name = "prj" })}"
}
`,
			},
		},
		{
			// Before 1.2.4, a template cannot call templatefile.
			name:  "templates that read files",
			since: "1.2.4",
			layout: []string{
				`f:units/app/outer.tftpl:${trimspace(templatefile("inner.tftpl", { name = name }))}-${trimspace(file("outer.txt"))}`,
				`f:units/app/inner.tftpl:${name}-${trimspace(file("inner.txt"))}`,
				`f:units/app/inner.txt:inner`,
				`f:units/app/outer.txt:outer`,
				`f:units/app/terragrunt.hcl:terraform {
  source = "https://some.etc/${templatefile("outer.tftpl", { name = "prj" })}"
}
`,
			},
		},
		{
			// The versions return different errors, so each reads another
			// var file.
			name: "var files whose paths depend on the default retryable errors",
			layout: []string{
				`f:vars/14.tfvars:x = 14`,
				`f:vars/15.tfvars:x = 15`,
				`f:vars/30.tfvars:x = 30`,
				`f:app/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands           = ["plan"]
    required_var_files = ["../vars/${length(get_default_retryable_errors())}.tfvars"]
  }
}

locals {
  vars = read_tfvars_file("../vars/${length(get_default_retryable_errors())}.tfvars")
}
`,
			},
		},
		{
			// Terragrunt runs the commands, also where no fact needs them.
			name: "reads whose paths need the output of commands",
			layout: []string{
				`f:data/prod.txt:prod`,
				`f:cfg/prod.hcl:locals {}`,
				`f:vars/prod.tfvars:x = 1`,
				`f:prod.hcl:locals {}`,
				`f:app/terragrunt.hcl:` + prjSource + `
locals {
  name  = run_cmd("--terragrunt-quiet", "echo", "prod")
  data  = file("../data/${local.name}.txt")
  cfg   = read_terragrunt_config("../cfg/${local.name}.hcl")
  vars  = read_tfvars_file("../vars/${local.name}.tfvars")
  root  = find_in_parent_folders("${local.name}.hcl")
  files = [for name in split(",", run_cmd("--terragrunt-quiet", "echo", "prod")) : file("../data/${name}.txt")]
}
`,
			},
			reads: []string{"/cfg/prod.hcl", "/vars/prod.tfvars"},
		},
		{
			name: "values of functions",
			layout: []string{
				`f:env/app/terragrunt.hcl:feature "tier" {
  default = "basic"
}

locals {
  name    = "prj"
  full    = "${local.name}-${feature.tier.value}"
  command = run_cmd("--terragrunt-quiet", "echo", "from-command")
  env     = get_env("TM_TEST_TG_CONFORMANCE_UNSET", "from-default")
  dirs    = split("/", get_path_from_repo_root())
  merged  = merge({ a = "1" }, { b = "2" })
}

terraform {
  source = "https://some.etc/${local.full}/${local.command}/${local.env}/${local.dirs[0]}/${basename(get_terragrunt_dir())}/${local.merged.b}"
}

dependencies {
  paths = [
    "${get_repo_root()}/shared",
    "${get_terragrunt_dir()}/${get_path_to_repo_root()}/network",
  ]
}
`,
				`f:shared/terragrunt.hcl:` + prjSource,
				`f:network/terragrunt.hcl:` + prjSource,
			},
		},
		{
			// get_env fails on a variable that is not set and has no
			// default.
			name: "source that depends on an environment variable that is not set",
			layout: []string{
				`f:app/terragrunt.hcl:terraform {
  source = "https://some.etc/${get_env("TM_TEST_TG_CONFORMANCE_UNSET")}"
}
`,
			},
			fails: true,
		},
		{
			name: "try of an environment variable that is not set",
			layout: []string{
				`f:app/terragrunt.hcl:terraform {
  source = "https://some.etc/${try(get_env("TM_TEST_TG_CONFORMANCE_UNSET"), "fallback")}"
}
`,
			},
		},
		{
			name: "JSON syntax",
			layout: []string{
				`f:root.hcl:dependencies {
  paths = ["../shared"]
}
`,
				`f:common.tfvars:hello = "world"`,
				`f:app/terragrunt.hcl.json:{
  "include": {
    "root": {
      "path": "${find_in_parent_folders(\"root.hcl\")}"
    }
  },
  "locals": {
    "name": "prj"
  },
  "terraform": {
    "source": "https://some.etc/${local.name}",
    "extra_arguments": {
      "vars": {
        "commands": ["plan"],
        "required_var_files": ["${find_in_parent_folders(\"common.tfvars\")}"]
      }
    }
  },
  "dependency": {
    "vpc": {
      "config_path": "../vpc",
      "skip_outputs": true
    },
    "cache": {
      "config_path": "../cache",
      "enabled": false
    }
  },
  "dependencies": {
    "paths": ["../db"]
  },
  "inputs": {
    "count": 2,
    "enabled": true
  }
}
`,
				`f:bare/terragrunt.hcl.json:{
  "include": {
    "path": "../root.hcl"
  },
  "terraform": {
    "source": "https://some.etc/bare"
  }
}
`,
				`f:vpc/terragrunt.hcl:` + prjSource,
				`f:cache/terragrunt.hcl:` + prjSource,
				`f:db/terragrunt.hcl:` + prjSource,
				`f:shared/terragrunt.hcl:` + prjSource,
			},
		},
		{
			name: "attributes that are null",
			layout: []string{
				`f:root.hcl:terraform {
  source = "https://some.etc/root"
}
`,
				`f:nosource/terragrunt.hcl:terraform {
  source = null
}
`,
				`f:inherits/terragrunt.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = null
  expose         = null
}

terraform {
  source = null
}
`,
				`f:app/terragrunt.hcl:` + prjSource + `
dependency "db" {
  config_path  = "../db"
  enabled      = null
  skip_outputs = true
}
`,
				`f:db/terragrunt.hcl:` + prjSource,
			},
		},
		{
			// A null in the unit does not enable the dependency again.
			name: "dependency that an include disables and a deep merge keeps disabled",
			layout: []string{
				`f:root.hcl:dependency "db" {
  config_path = "../db"
  enabled     = false
}
`,
				`f:app/terragrunt.hcl:` + prjSource + `
include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

dependency "db" {
  config_path  = "../db"
  enabled      = null
  skip_outputs = true
}
`,
				`f:db/terragrunt.hcl:` + prjSource,
			},
		},
		{
			name: "configuration read that has includes",
			layout: []string{
				`f:common.hcl:terraform {
  source = "https://some.etc/common"
}

inputs = {
  region = "eu"
  tags = {
    a = "1"
  }
}
`,
				`f:other/terragrunt.hcl:include "common" {
  path = find_in_parent_folders("common.hcl")
}

inputs = {
  own = "own"
  tags = {
    b = "2"
  }
}
`,
				`f:deep/terragrunt.hcl:include "common" {
  path           = find_in_parent_folders("common.hcl")
  merge_strategy = "deep"
}

inputs = {
  tags = {
    b = "2"
  }
}
`,
				`f:app/terragrunt.hcl:locals {
  other = read_terragrunt_config("../other/terragrunt.hcl")
  deep  = read_terragrunt_config("../deep/terragrunt.hcl")
}

terraform {
  source = "${local.other.terraform.source}/${local.other.inputs.region}-${local.other.inputs.own}-${join("", keys(local.other.inputs.tags))}-${join("", keys(local.deep.inputs.tags))}"
}
`,
			},
			reads: []string{"/other/terragrunt.hcl", "/deep/terragrunt.hcl"},
		},
		{
			// Without an include, the functions of the include refer to the
			// unit itself.
			name: "path functions of the include without an include",
			layout: []string{
				`f:app/terragrunt.hcl:terraform {
  source = "https://some.etc/${path_relative_to_include()}/${path_relative_from_include()}/${basename(get_parent_terragrunt_dir())}"
}
`,
			},
		},
		{
			// Terragrunt 0.88.0 and later ignore the feature flags of
			// TG_FEATURE when the command line sets any. Terragrunt 0.82.0
			// merges them, so it passes another var file. The extractor
			// tracks both.
			name: "feature flags of TG_FEATURE and of the command line",
			env: tg.Env{
				Vars:     map[string]string{"TG_FEATURE": "a=true"},
				Features: []string{"b=true"},
			},
			layout: []string{
				`f:a-true.tfvars:`,
				`f:a-false.tfvars:`,
				`f:b-true.tfvars:`,
				`f:b-false.tfvars:`,
				`f:app/terragrunt.hcl:feature "a" {
  default = false
}

feature "b" {
  default = false
}

terraform {
  source = "https://some.etc/prj"

  extra_arguments "vars" {
    commands = ["plan"]
    required_var_files = [
      "${get_terragrunt_dir()}/../a-${feature.a.value}.tfvars",
      "${get_terragrunt_dir()}/../b-${feature.b.value}.tfvars",
    ]
  }
}
`,
			},
		},
		{
			// Before 0.91.3, --terragrunt-no-cache is not an option, so
			// Terragrunt runs it as the command, and fails.
			name: "run_cmd with both cache options",
			layout: []string{
				`f:app/terragrunt.hcl:terraform {
  source = "https://some.etc/${run_cmd("--terragrunt-global-cache", "--terragrunt-no-cache", "echo", "x")}"
}
`,
			},
			fails: true,
		},
		{
			name: "configuration read whose deep merge sets a dependency config_path to null",
			layout: []string{
				`f:root.hcl:dependency "db" {
  config_path = "../db"
}
`,
				`f:cfg/app.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

dependency "db" {
  config_path = null
}
`,
				`f:app/terragrunt.hcl:locals {
  app = read_terragrunt_config("../cfg/app.hcl")
}

terraform {
  source = "https://some.etc/${local.app.dependency.db.config_path}"
}
`,
			},
			fails: true,
		},
		{
			// The block that sets config_path to null must disable itself.
			name: "dependency that sets config_path to null in a deep merge with an include that disables it",
			layout: []string{
				`f:root.hcl:dependency "db" {
  config_path = "../db"
  enabled     = false
}
`,
				`f:app/terragrunt.hcl:` + prjSource + `
include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

dependency "db" {
  config_path = null
}
`,
			},
			fails: true,
		},
		{
			// Terragrunt decodes the dependency blocks as a whole, so it
			// fails on a config_path that fails, also in a disabled block,
			// and on an enabled or a path of dependencies.paths that fails.
			name: "dependencies that fail",
			layout: []string{
				`f:path/terragrunt.hcl:` + prjSource + `
dependency "db" {
  config_path = file("missing.txt")
}
`,
				`f:local/terragrunt.hcl:` + prjSource + `
locals {
  db = file("missing.txt")
}

dependency "db" {
  config_path = local.db
}
`,
				`f:disabled/terragrunt.hcl:` + prjSource + `
dependency "db" {
  config_path = file("missing.txt")
  enabled     = false
}
`,
				`f:enabled/terragrunt.hcl:` + prjSource + `
dependency "db" {
  config_path = "../db"
  enabled     = file("missing.txt") == "true"
}
`,
				`f:paths/terragrunt.hcl:` + prjSource + `
dependencies {
  paths = ["../db", file("missing.txt")]
}
`,
			},
			fails: true,
		},
		{
			// Terragrunt evaluates the locals, the defaults of the feature
			// flags and these blocks of a unit and of the files that it
			// merges, whatever uses them.
			name: "values that fail and that no other value uses",
			layout: []string{
				`f:incl/locals.hcl:locals { a = file("missing.txt") }`,
				`f:incl/source.hcl:terraform { source = file("missing.txt") }`,
				`f:local/terragrunt.hcl:` + prjSource + `
locals {
  a = read_terragrunt_config("missing.hcl")
}
`,
				`f:env/terragrunt.hcl:` + prjSource + `
locals {
  a = get_env("TM_TEST_NOT_SET")
}
`,
				`f:cycle/terragrunt.hcl:` + prjSource + `
locals {
  a = local.a
}
`,
				`f:included-local/terragrunt.hcl:` + prjSource + `
include "a" {
  path = "../incl/locals.hcl"
}
`,
				`f:included-source/terragrunt.hcl:` + prjSource + `
include "a" {
  path = "../incl/source.hcl"
}
`,
				`f:cfg/cfg.hcl:include "a" {
  path = "../incl/locals.hcl"
}
`,
				`f:read/terragrunt.hcl:` + prjSource + `
locals {
  a = read_terragrunt_config("../cfg/cfg.hcl")
}
`,
				`f:feature/terragrunt.hcl:` + prjSource + `
feature "a" {
  default = file("missing.txt")
}
`,
				`f:feature-ref/terragrunt.hcl:` + prjSource + `
feature "a" {
  default = "a"
}

feature "b" {
  default = feature.a.value
}
`,
				`f:arguments/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  extra_arguments "a" {
    commands  = ["plan"]
    arguments = [file("missing.txt")]
  }
}
`,
				`f:hook/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  before_hook "a" {
    commands = ["plan"]
    execute  = [file("missing.txt")]
  }
}
`,
				`f:mock/terragrunt.hcl:` + prjSource + `
dependency "a" {
  config_path  = "../a"
  enabled      = false
  mock_outputs = { b = file("missing.txt") }
}
`,
				`f:exclude/terragrunt.hcl:` + prjSource + `
exclude {
  if      = file("missing.txt")
  actions = ["all"]
}
`,
				`f:exclude-json/terragrunt.hcl.json:{
  "terraform": {"source": "https://some.etc/prj"},
  "exclude": {"if": "${file(\"missing.txt\")}", "actions": ["all"]}
}
`,
				`f:errors/terragrunt.hcl:` + prjSource + `
errors {
  retry "a" {
    retryable_errors   = [file("missing.txt")]
    max_attempts       = 1
    sleep_interval_sec = 1
  }
}
`,
			},
			fails: true,
		},
		{
			// read_terragrunt_config fails if a local of a file that the
			// configuration includes fails, so that try takes the fallback.
			name: "try of a configuration read whose include has a local that fails",
			layout: []string{
				`f:incl/locals.hcl:locals { a = file("missing.txt") }`,
				`f:cfg/cfg.hcl:include "a" {
  path = "../incl/locals.hcl"
}

locals {
  name = "cfg"
}
`,
				`f:app/terragrunt.hcl:locals {
  name = try(read_terragrunt_config("../cfg/cfg.hcl").locals.name, "fallback")
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
			},
		},
		{
			// Since 1.2.4, Terragrunt does not evaluate an include that it
			// does not merge.
			name:    "local that fails in an include that is not merged",
			failsIn: []string{"0.82.0", "0.88.0", "0.91.3", "1.0.0"},
			layout: []string{
				`f:root.hcl:locals { a = file("missing.txt") }`,
				`f:app/terragrunt.hcl:` + prjSource + `
include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "no_merge"
}
`,
			},
		},
		{
			// Before 1.2.4, Terragrunt loads a unit whose dependency block
			// sets config_path to null without the dependency, if no deep
			// merge merges the block. Since 1.2.4 it rejects such a block,
			// unless the block disables itself.
			name:    "dependency whose config_path is null",
			failsIn: []string{"1.2.4"},
			layout: []string{
				`f:app/terragrunt.hcl:` + prjSource + `
locals {
  use = false
}

dependency "db" {
  config_path  = local.use ? "../db" : null
  mock_outputs = { x = 1 }
}
`,
				`f:null.hcl:dependency "db" {
  config_path = null
}
`,
				`f:included/terragrunt.hcl:` + prjSource + `
include "null" {
  path = find_in_parent_folders("null.hcl")
}
`,
			},
		},
		{
			name: "configuration read with a disabled dependency whose config_path is null",
			layout: []string{
				`f:cfg/app.hcl:dependency "db" {
  config_path = null
  enabled     = false
}
`,
				`f:app/terragrunt.hcl:locals {
  app = read_terragrunt_config("../cfg/app.hcl")
}

terraform {
  source = "https://some.etc/${local.app.dependency.db.enabled}"
}
`,
			},
		},
		{
			// Before 1.2.4, Terragrunt fails to deep merge a config_path
			// that is null. Since then, the block that sets it to null
			// can disable itself, and the deep merge keeps the path of
			// the include.
			name:  "disabled dependency that sets config_path to null in a deep merge",
			since: "1.2.4",
			layout: []string{
				`f:root.hcl:dependency "db" {
  config_path = "../db"
}
`,
				`f:cfg/app.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

dependency "db" {
  config_path = null
  enabled     = false
}
`,
				`f:app/terragrunt.hcl:` + prjSource + `
include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

dependency "db" {
  config_path = null
  enabled     = false
}
`,
				`f:reader/terragrunt.hcl:locals {
  app = read_terragrunt_config("../cfg/app.hcl")
}

terraform {
  source = "https://some.etc/${local.app.dependency.db.config_path}"
}
`,
				`f:db/terragrunt.hcl:` + prjSource,
			},
		},
		{
			// A null in the inputs replaces the input of the include. An
			// inputs attribute that is null is not set.
			name: "inputs that are null in a configuration read",
			layout: []string{
				`f:root.hcl:inputs = {
  a = "x"
  t = {
    a = "x"
    b = "y"
  }
}
`,
				`f:cfg/shallow.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

inputs = {
  a = null
}
`,
				`f:cfg/deep.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

inputs = {
  a = null
  t = {
    a = null
  }
}
`,
				`f:cfg/none.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

inputs = null
`,
				`f:app/terragrunt.hcl:locals {
  shallow = read_terragrunt_config("../cfg/shallow.hcl").inputs
  deep    = read_terragrunt_config("../cfg/deep.hcl").inputs
  none    = read_terragrunt_config("../cfg/none.hcl").inputs
}

terraform {
  source = "https://some.etc/${local.shallow.a == null ? "null" : local.shallow.a}-${local.deep.a == null ? "null" : local.deep.a}-${local.deep.t.a == null ? "null" : local.deep.t.a}-${local.deep.t.b}-${local.none.a}"
}
`,
			},
		},
		{
			// Terragrunt stops at the first argument of try that does not
			// fail. own has the file that the first argument reads, fallback
			// has not.
			name: "try with configurations found in parent folders",
			layout: []string{
				`f:application.hcl:locals {
  name = "parent"
}
`,
				`f:own/application.hcl:locals {
  name = "own"
}
`,
				`f:own/terragrunt.hcl:` + tryUnit,
				`f:fallback/terragrunt.hcl:` + tryUnit,
			},
			reads: []string{"/own/application.hcl", "/application.hcl"},
		},
		{
			// The variable of the for expression hides local, so the first
			// argument of try fails and Terragrunt reads the fallback. Before
			// 1.2.4, Terragrunt does not report the files that file reads.
			name:  "try in a for expression whose variable is named like a configuration variable",
			since: "1.2.4",
			layout: []string{
				`f:app/fallback.txt:fallback`,
				`f:app/terragrunt.hcl:` + prjSource + `
locals {
  name = "a"
  docs = [for local in [1] : try(local.name, file("fallback.txt"))]
}
`,
			},
			reads: []string{"/app/fallback.txt"},
		},
		{
			// The feature flags of an autoinclude file are not the ones of
			// the unit, and the relative path of an include of the
			// autoinclude file of an included file is relative to the unit.
			name:  "autoinclude files with feature flags and includes",
			since: "1.2.4",
			layout: []string{
				`f:feat/terragrunt.hcl:terraform {
  source = "https://some.etc/${try(feature.tier.value, "none")}"
}
`,
				`f:feat/terragrunt.autoinclude.hcl:feature "tier" {
  default = "auto"
}
`,
				`f:inc/root.hcl:` + prjSource,
				`f:inc/terragrunt.autoinclude.hcl:include "common" {
  path = "common.hcl"
}
`,
				`f:inc/common.hcl:terraform {
  source = "https://some.etc/inc"
}
`,
				`f:web/common.hcl:terraform {
  source = "https://some.etc/web"
}
`,
				`f:web/terragrunt.hcl:include "root" {
  path = "../inc/root.hcl"
}
`,
			},
		},
		{
			// Before 1.1.0, Terragrunt ignores the autoinclude file and
			// fails to deep merge the config_path that is null. Since
			// then, the autoinclude file replaces the block, and only the
			// block that is left counts.
			name:    "dependency set to null in a deep merge that an autoinclude file replaces",
			failsIn: []string{"0.82.0", "0.88.0", "0.91.3", "1.0.0"},
			layout: []string{
				`f:root.hcl:dependency "db" {
  config_path = "../db"
}
`,
				`f:app/terragrunt.hcl:` + prjSource + `
include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "deep"
}

dependency "db" {
  config_path = null
}
`,
				`f:app/terragrunt.autoinclude.hcl:dependency "db" {
  config_path  = "../db"
  skip_outputs = true
}
`,
			},
		},
		{
			// Terragrunt before 1.1.0 ignores the autoinclude file, so the
			// extractor loads the unit, as these versions do.
			name:    "autoinclude file that is not valid",
			failsIn: []string{"1.2.4"},
			layout: []string{
				`f:app/terragrunt.hcl:` + prjSource,
				`f:app/terragrunt.autoinclude.hcl:locals {
  x =
`,
			},
		},
		{
			// Since 1.1.0, Terragrunt merges the autoinclude file of the
			// directory of a configuration into it: of a unit, of a file
			// that a unit includes, and of a configuration that is read.
			// Older versions ignore the file, so the extractor reports more
			// for them than they do.
			name:  "autoinclude files",
			since: "1.2.4",
			layout: []string{
				`f:app/terragrunt.hcl:` + prjSource + `
dependency "db" {
  config_path  = "../db"
  skip_outputs = true
}

dependency "store" {
  config_path  = "../cache"
  skip_outputs = true
}
`,
				`f:app/terragrunt.autoinclude.hcl:dependency "vpc" {
  config_path  = "../vpc"
  skip_outputs = true
}

dependency "store" {
  config_path  = "../vpc"
  skip_outputs = true
}

dependencies {
  paths = ["../cache"]
}

locals {
  cfg = file("cfg.txt")
}
`,
				`f:app/cfg.txt:cfg`,
				`f:over/terragrunt.hcl:` + prjSource,
				`f:over/terragrunt.autoinclude.hcl:terraform {
  source = "https://some.etc/auto"
}
`,
				`f:no-source/terragrunt.hcl:locals {
  name = "no-source"
}
`,
				`f:no-source/terragrunt.autoinclude.hcl:terraform {
  source = "https://some.etc/auto"
}
`,
				`f:inc/root.hcl:` + prjSource,
				`f:inc/terragrunt.autoinclude.hcl:dependency "net" {
  config_path  = "${get_terragrunt_dir()}/../net"
  skip_outputs = true
}

locals {
  data = file("data.txt")
}

inputs = {
  tier = "auto"
}
`,
				`f:inc/data.txt:data`,
				`f:web/terragrunt.hcl:include "root" {
  path = "../inc/root.hcl"
}
`,
				`f:exposed/terragrunt.hcl:include {
  path   = "../inc/root.hcl"
  expose = true
}

terraform {
  source = "https://some.etc/${include.inputs.tier}"
}
`,
				`f:shared/common.hcl:inputs = {
  region = "eu"
}
`,
				`f:shared/terragrunt.autoinclude.hcl:locals {
  x = file("x.txt")
}

inputs = {
  region = "auto"
}
`,
				`f:shared/x.txt:x`,
				`f:api/terragrunt.hcl:locals {
  common = read_terragrunt_config("../shared/common.hcl")
}

terraform {
  source = "https://some.etc/${local.common.inputs.region}"
}
`,
				`f:cache/terragrunt.hcl:` + prjSource,
				`f:db/terragrunt.hcl:` + prjSource,
				`f:net/terragrunt.hcl:` + prjSource,
				`f:vpc/terragrunt.hcl:` + prjSource,
			},
			reads: []string{"/app/cfg.txt", "/inc/data.txt", "/shared/x.txt"},
		},
		{
			// Terragrunt parses an exposed include as a whole, so it fails
			// on a part that fails, also in try. The extractor must not
			// take such a source as one that is not known.
			name: "source that fails in an exposed include",
			layout: []string{
				`f:inc/local.hcl:locals { name = file("missing.txt") }`,
				`f:inc/inputs.hcl:inputs = { name = file("missing.txt") }`,
				`f:inc/chained.hcl:locals {
  a = file("missing.txt")
  b = "x-${local.a}"
}
`,
				`f:local/terragrunt.hcl:` + exposeInclude("local") + `
terraform {
  source = "https://some.etc/${include.root.locals.name}"
}
`,
				`f:whole/terragrunt.hcl:` + exposeInclude("local") + `
terraform {
  source = "https://some.etc/${jsonencode(include.root)}"
}
`,
				`f:inputs/terragrunt.hcl:` + exposeInclude("inputs") + `
terraform {
  source = "https://some.etc/${include.root.inputs.name}"
}
`,
				`f:chained/terragrunt.hcl:` + exposeInclude("chained") + `
terraform {
  source = "https://some.etc/${include.root.locals.b}"
}
`,
				`f:own-local/terragrunt.hcl:` + exposeInclude("local") + `
locals {
  name = include.root.locals.name
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
				`f:try/terragrunt.hcl:` + exposeInclude("local") + `
terraform {
  source = "https://some.etc/${try(include.root.locals.name, "fallback")}"
}
`,
			},
			fails: true,
		},
		{
			// read_terragrunt_config evaluates the configuration as a
			// whole, and fails on any part that fails.
			name: "source that fails in a configuration read",
			layout: []string{
				`f:cfg/fails.hcl:locals { name = file("missing.txt") }`,
				`f:cfg/other-fails.hcl:locals {
  name = "ok"
  bad  = file("missing.txt")
}
`,
				`f:part/terragrunt.hcl:locals {
  cfg = read_terragrunt_config("../cfg/fails.hcl")
}

terraform {
  source = "https://some.etc/${local.cfg.locals.name}"
}
`,
				`f:other-part/terragrunt.hcl:locals {
  cfg = read_terragrunt_config("../cfg/other-fails.hcl")
}

terraform {
  source = "https://some.etc/${local.cfg.locals.name}"
}
`,
			},
			fails: true,
		},
		{
			// try catches a configuration that read_terragrunt_config
			// fails to read, also if the part that is read does not fail.
			name: "try of a configuration read that fails",
			layout: []string{
				`f:cfg/fails.hcl:locals { name = file("missing.txt") }`,
				`f:cfg/other-fails.hcl:locals {
  name = "ok"
  bad  = file("missing.txt")
}
`,
				`f:whole/terragrunt.hcl:locals {
  cfg = try(read_terragrunt_config("../cfg/fails.hcl"), { locals = { name = "fallback" } })
}

terraform {
  source = "https://some.etc/${local.cfg.locals.name}"
}
`,
				`f:part/terragrunt.hcl:locals {
  name = try(read_terragrunt_config("../cfg/other-fails.hcl").locals.name, "fallback")
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
			},
		},
		{
			// Terragrunt fails on a configuration that reads itself,
			// directly or through another configuration. Before 1.2.4,
			// Terragrunt overflows its stack or does not stop.
			name:  "source that depends on a configuration that reads itself",
			since: "1.2.4",
			layout: []string{
				`f:self/terragrunt.hcl:locals {
  name = "self"
  self = read_terragrunt_config("terragrunt.hcl")
}

terraform {
  source = "https://some.etc/${local.self.locals.name}"
}
`,
				`f:cfg/other.hcl:locals {
  name  = "other"
  cycle = read_terragrunt_config("../cycle/terragrunt.hcl")
}
`,
				`f:cycle/terragrunt.hcl:locals {
  other = read_terragrunt_config("../cfg/other.hcl")
}

terraform {
  source = "https://some.etc/${local.other.locals.name}"
}
`,
			},
			fails: true,
		},
		{
			// try catches the configuration that reads itself, also when
			// an included file reads the unit. Before 1.2.4, Terragrunt
			// overflows its stack or does not stop.
			name:  "try of a configuration that reads itself",
			since: "1.2.4",
			layout: []string{
				`f:self/terragrunt.hcl:locals {
  self = try(read_terragrunt_config("terragrunt.hcl"), { locals = { name = "fallback" } })
}

terraform {
  source = "https://some.etc/${local.self.locals.name}"
}
`,
				`f:cfg/other.hcl:locals {
  name  = "other"
  cycle = read_terragrunt_config("../cycle/terragrunt.hcl")
}
`,
				`f:cycle/terragrunt.hcl:locals {
  other = try(read_terragrunt_config("../cfg/other.hcl"), { locals = { name = "fallback" } })
}

terraform {
  source = "https://some.etc/${local.other.locals.name}"
}
`,
				`f:inc/root.hcl:locals {
  unit = try(read_terragrunt_config("${get_original_terragrunt_dir()}/terragrunt.hcl").locals.name, "fallback")
}

terraform {
  source = "https://some.etc/${local.unit}"
}
`,
				`f:included/terragrunt.hcl:include "root" {
  path = "../inc/root.hcl"
}

locals {
  name = "unit"
}
`,
			},
		},
		{
			name: "source that fails in the default of a feature flag",
			layout: []string{
				`f:root.hcl:feature "name" {
  default = file("missing.txt")
}
`,
				`f:include/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "https://some.etc/${feature.name.value}"
}
`,
				`f:own/terragrunt.hcl:feature "name" {
  default = file("missing.txt")
}

terraform {
  source = "https://some.etc/${feature.name.value}"
}
`,
				`f:refers/terragrunt.hcl:feature "region" {
  default = "eu"
}

feature "module" {
  default = "prj-${feature.region.value}"
}

terraform {
  source = "https://some.etc/${feature.module.value}"
}
`,
			},
			fails: true,
		},
		{
			// Terragrunt fails on a feature flag without a default, whether
			// or not a value refers to it, also in try.
			name: "feature flag without a default",
			layout: []string{
				`f:root.hcl:feature "x" {}
`,
				`f:refers/terragrunt.hcl:feature "x" {}

terraform {
  source = "https://some.etc/${feature.x.value}"
}
`,
				`f:try/terragrunt.hcl:feature "x" {}

terraform {
  source = "https://some.etc/${try(feature.x.value, "prj")}"
}
`,
				`f:unused/terragrunt.hcl:feature "x" {}

terraform {
  source = "https://some.etc/prj"
}
`,
				`f:include/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "https://some.etc/prj"
}
`,
			},
			fails: true,
		},
		{
			// Terragrunt fails also if the environment sets the flag.
			name: "feature flag without a default that the environment sets",
			env:  tg.Env{Vars: map[string]string{"TG_FEATURE": "x=prj"}},
			layout: []string{
				`f:refers/terragrunt.hcl:feature "x" {}

terraform {
  source = "https://some.etc/${feature.x.value}"
}
`,
				`f:unused/terragrunt.hcl:feature "x" {}

terraform {
  source = "https://some.etc/prj"
}
`,
			},
			fails: true,
		},
		{
			name: "configuration read with a feature flag without a default",
			layout: []string{
				`f:cfg.hcl:feature "x" {}

locals {
  name = "prj"
}
`,
				`f:refers/terragrunt.hcl:locals {
  cfg = read_terragrunt_config("../cfg.hcl")
}

terraform {
  source = "https://some.etc/${local.cfg.locals.name}"
}
`,
			},
			fails: true,
		},
		{
			// try catches the failure of read_terragrunt_config.
			name: "configuration read in try with a feature flag without a default",
			layout: []string{
				`f:cfg.hcl:feature "x" {}

locals {
  name = "cfg"
}
`,
				`f:app/terragrunt.hcl:locals {
  cfg = try(read_terragrunt_config("../cfg.hcl"), { locals = { name = "prj" } })
}

terraform {
  source = "https://some.etc/${local.cfg.locals.name}"
}
`,
			},
		},
		{
			// try catches the failure of read_terragrunt_config on a
			// configuration that fails to load. Terragrunt reads the files
			// that it loads before it fails, and a change to them can make
			// the configuration load.
			name: "configuration read in try that fails to load its includes",
			layout: []string{
				`f:shared/base.hcl:locals {
  base = "b"
}
`,
				`f:shared/feature.hcl:feature "x" {}
`,
				`f:shared/broken.hcl:locals {
`,
				`f:shared/nested.hcl:include "base" {
  path = "base.hcl"
}
`,
				`f:shared/feature/cfg.hcl:include "feature" {
  path = "../feature.hcl"
}

locals {
  name = "new"
}
`,
				`f:feature/terragrunt.hcl:locals {
  name = try(read_terragrunt_config("../shared/feature/cfg.hcl").locals.name, "fallback")
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
				`f:shared/broken/cfg.hcl:include "base" {
  path = "../base.hcl"
}

include "broken" {
  path = "../broken.hcl"
}

locals {
  name = "new"
}
`,
				`f:broken/terragrunt.hcl:locals {
  name = try(read_terragrunt_config("../shared/broken/cfg.hcl").locals.name, "fallback")
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
				`f:shared/missing/cfg.hcl:include "base" {
  path = "../base.hcl"
}

include "missing" {
  path = "../missing.hcl"
}

locals {
  name = "new"
}
`,
				`f:missing/terragrunt.hcl:locals {
  name = try(read_terragrunt_config("../shared/missing/cfg.hcl").locals.name, "fallback")
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
				`f:shared/nested/cfg.hcl:include "base" {
  path = "../base.hcl"
}

include "nested" {
  path = "../nested.hcl"
}

locals {
  name = "new"
}
`,
				`f:nested/terragrunt.hcl:locals {
  name = try(read_terragrunt_config("../shared/nested/cfg.hcl").locals.name, "fallback")
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
			},
			reads: []string{
				"/shared/feature/cfg.hcl", "/shared/broken/cfg.hcl",
				"/shared/missing/cfg.hcl", "/shared/nested/cfg.hcl",
			},
		},
		{
			// Since 1.1.0, read_terragrunt_config also fails on an
			// autoinclude file that fails to load. Older versions ignore
			// the file, and read the configuration.
			name:  "configuration read in try that fails to load its autoinclude file",
			since: "1.2.4",
			layout: []string{
				`f:shared/base.hcl:locals {
  base = "b"
}
`,
				`f:shared/missing/cfg.hcl:locals {
  name = "new"
}
`,
				`f:shared/missing/terragrunt.autoinclude.hcl:include "base" {
  path = "../base.hcl"
}

include "missing" {
  path = "../missing.hcl"
}
`,
				`f:missing/terragrunt.hcl:locals {
  name = try(read_terragrunt_config("../shared/missing/cfg.hcl").locals.name, "fallback")
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
			},
			reads: []string{"/shared/missing/cfg.hcl", "/shared/missing.hcl"},
		},
		{
			// Before 1.2.4, Terragrunt also fails on the feature flags of an
			// included file that is not merged.
			name: "included file that is not merged with a feature flag without a default",
			layout: []string{
				`f:root.hcl:feature "x" {}
`,
				`f:app/terragrunt.hcl:include "root" {
  path           = find_in_parent_folders("root.hcl")
  merge_strategy = "no_merge"
}

terraform {
  source = "https://some.etc/prj"
}
`,
			},
			failsIn: []string{"0.82.0", "0.88.0", "0.91.3", "1.0.0"},
		},
		{
			// The variable include of an include without label that is not
			// exposed is null, and a labeled include that is not exposed has
			// no values. The extractor must not take a reference to them as
			// a value that is not known.
			name: "reference to an include that is not exposed",
			layout: []string{
				`f:root.hcl:locals { name = "vpc" }`,
				`f:bare/terragrunt.hcl:include {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "https://some.etc/${include.locals.name}"
}
`,
				`f:bare-local/terragrunt.hcl:include {
  path = find_in_parent_folders("root.hcl")
}

locals {
  name = include.locals.name
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
				`f:bare-dependency/terragrunt.hcl:include {
  path = find_in_parent_folders("root.hcl")
}

dependency "vpc" {
  config_path  = "../${include.locals.name}"
  skip_outputs = true
}
` + prjSource,
				`f:labeled-local/terragrunt.hcl:include "root" {
  path = find_in_parent_folders("root.hcl")
}

locals {
  name = include.root.locals.name
}

terraform {
  source = "https://some.etc/${local.name}"
}
`,
			},
			fails: true,
		},
		{
			name: "include without label that is not exposed in try and as a whole",
			layout: []string{
				`f:root.hcl:locals { name = "vpc" }`,
				`f:try/terragrunt.hcl:include {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "https://some.etc/${try(include.locals.name, "fallback")}"
}
`,
				`f:whole/terragrunt.hcl:include {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "https://some.etc/${jsonencode(include)}"
}
`,
			},
		},
		{
			// Terragrunt before 1.1.0 ignores the autoinclude files, so the
			// extractor loads the units, as these versions do.
			name:    "source that fails in an autoinclude file",
			failsIn: []string{"1.2.4"},
			layout: []string{
				`f:inc/root.hcl:inputs = { name = "ok" }`,
				`f:inc/terragrunt.autoinclude.hcl:inputs = { name = file("missing.txt") }`,
				`f:cfg/cfg.hcl:inputs = { name = "ok" }`,
				`f:cfg/terragrunt.autoinclude.hcl:inputs = { name = file("missing.txt") }`,
				`f:include/terragrunt.hcl:include "root" {
  path   = "../inc/root.hcl"
  expose = true
}

terraform {
  source = "https://some.etc/${include.root.inputs.name}"
}
`,
				`f:read/terragrunt.hcl:locals {
  cfg = read_terragrunt_config("../cfg/cfg.hcl")
}

terraform {
  source = "https://some.etc/${local.cfg.inputs.name}"
}
`,
			},
		},
		{
			// Terragrunt converts a string to a boolean as HCL does: "1"
			// and "0" are booleans too.
			name: "booleans of an include and of dependencies given as strings",
			layout: []string{
				`f:inc/root.hcl:inputs = { name = "ok" }`,
				`f:db/terragrunt.hcl:` + prjSource,
				`f:vpc/terragrunt.hcl:` + prjSource,
				`f:app/terragrunt.hcl:include "root" {
  path   = "../inc/root.hcl"
  expose = "1"
}

dependency "db" {
  config_path = "../db"
  enabled     = "0"
}

dependency "vpc" {
  config_path = "../vpc"
  enabled     = "1"
}

terraform {
  source = "https://some.etc/${include.root.inputs.name}"
}
`,
			},
		},
		{
			name: "dependency enabled given as a string HCL does not convert",
			layout: []string{
				`f:app/terragrunt.hcl:` + prjSource + `
dependency "db" {
  config_path = "../db"
  enabled     = "True"
}
`,
			},
			fails: true,
		},
		{
			name: "include expose given as a string HCL does not convert",
			layout: []string{
				`f:inc/root.hcl:inputs = { name = "ok" }`,
				`f:app/terragrunt.hcl:` + prjSource + `
include "root" {
  path   = "../inc/root.hcl"
  expose = "t"
}
`,
			},
			fails: true,
		},
		{
			// Terragrunt calls AWS for the values that the facts need, and so
			// does the extractor. Terragrunt 0.82.0 uses the AWS SDK for Go
			// v1, which does not take the endpoints of AWS_ENDPOINT_URL_*, so
			// it would call AWS instead of the server of the tests.
			name:  "values that use the AWS identity",
			since: "0.88.0",
			env:   tg.Env{Vars: sharedFakeAWS().env()},
			reads: []string{"/app/123456789012.tfvars"},
			layout: []string{
				`f:modules/123456789012/main.tf:# the module of the account`,
				`f:test-alias.hcl:inputs = { root = true }`,
				`f:app/123456789012.tfvars:x = 1`,
				`f:AIDATESTER/terragrunt.hcl:` + prjSource,
				`f:tester/terragrunt.hcl:` + prjSource,
				`f:app/terragrunt.hcl:include "root" {
  path = "${get_terragrunt_dir()}/../${get_aws_account_alias()}.hcl"
}

locals {
  account = get_aws_account_id()
  vars    = read_tfvars_file("${local.account}.tfvars")
  unused  = get_aws_caller_identity_arn()
}

terraform {
  source = "../modules/${local.account}"
}

dependency "user" {
  config_path = "../${get_aws_caller_identity_user_id()}"
}

dependency "arn" {
  config_path = "../${split("/", get_aws_caller_identity_arn())[1]}"
}

inputs = {
  user = get_aws_caller_identity_user_id()
}
`,
			},
		},
		{
			// The configurations are read with the role that they set or
			// that they merge from an include. Terragrunt 0.82.0 does not
			// take the endpoint, as above.
			name:  "values that use the AWS identity of an IAM role",
			since: "0.88.0",
			env:   tg.Env{Vars: sharedFakeAWS().profileEnv(t)},
			layout: []string{
				`f:a.hcl:iam_role = "arn:aws:iam::111111111111:role/a"`,
				`f:b.hcl:iam_role = "arn:aws:iam::222222222222:role/b"`,
				`f:account.hcl:iam_role = "arn:aws:iam::444444444444:role/d"
locals {
  account = get_aws_account_id()
}
`,
				`f:root-123456789012.hcl:`,
				`f:root-333333333333.hcl:`,
				`f:own/terragrunt.hcl:iam_role = "arn:aws:iam::333333333333:role/c"
` + accountIDSource,
				`f:include/terragrunt.hcl:include "a" {
  path = "../a.hcl"
}
` + accountIDSource,
				`f:last/terragrunt.hcl:include "b" {
  path = "../b.hcl"
}

include "a" {
  path = "../a.hcl"
}
` + accountIDSource,
				`f:override/terragrunt.hcl:include "a" {
  path = "../a.hcl"
}

iam_role = "arn:aws:iam::333333333333:role/c"
` + accountIDSource,
				`f:no-merge/terragrunt.hcl:include "a" {
  path           = "../a.hcl"
  merge_strategy = "no_merge"
}
` + accountIDSource,
				`f:read/terragrunt.hcl:locals {
  read = read_terragrunt_config("../account.hcl")
}

iam_role = "arn:aws:iam::333333333333:role/c"

terraform {
  source = "https://some.etc/${local.read.locals.account}/${get_aws_account_id()}"
}
`,
				`f:local/terragrunt.hcl:locals {
  account = get_aws_account_id()
  roles   = { "123456789012" = "arn:aws:iam::333333333333:role/c" }
}

iam_role = lookup(local.roles, local.account, "arn:aws:iam::444444444444:role/d")

terraform {
  source = "https://some.etc/${local.account}"
}
`,
				`f:path/terragrunt.hcl:include "root" {
  path = "../root-${get_aws_account_id()}.hcl"
}

iam_role = "arn:aws:iam::333333333333:role/c"
` + accountIDSource,
				`f:token/terragrunt.hcl:iam_role = "arn:aws:iam::333333333333:role/c"
iam_web_identity_token = "token"
` + accountIDSource,
			},
		},
		{
			// With the access key in the environment, the role is not
			// assumed to read the configuration.
			name:  "values that use the AWS identity with an IAM role and an access key",
			since: "0.88.0",
			env:   tg.Env{Vars: sharedFakeAWS().env()},
			layout: []string{
				`f:app/terragrunt.hcl:iam_role = "arn:aws:iam::333333333333:role/c"
` + accountIDSource,
			},
		},
	}
}

// accountIDSource is a source that uses the id of the AWS account.
const accountIDSource = `
terraform {
  source = "https://some.etc/${get_aws_account_id()}"
}
`

// exposeInclude returns an include block that exposes the file inc/<name>.hcl
// as include.root.
func exposeInclude(name string) string {
	return `include "root" {
  path   = "../inc/` + name + `.hcl"
  expose = true
}
`
}

// tryUnit is a unit that reads configurations in try, with fallbacks.
const tryUnit = `locals {
  app = try(read_terragrunt_config("application.hcl"), read_terragrunt_config(find_in_parent_folders("application.hcl")))
  env = try(read_terragrunt_config(find_in_parent_folders("env.hcl")), null)
}

terraform {
  source = "https://some.etc/${local.app.locals.name}"
}
`

// terragruntUnit is what Terragrunt reports about a unit.
type terragruntUnit struct {
	source           string
	dependencyBlocks project.Paths
	after            project.Paths
	varFiles         project.Paths
}

// compareWithTerragrunt compares what the extractor and what Terragrunt say
// about the project at rootdir.
func compareWithTerragrunt(t *testing.T, terragrunt, ver, rootdir string, fixture conformanceFixture) {
	t.Helper()

	if fixture.fails {
		compareFailures(t, terragrunt, rootdir, fixture.env, true)
		return
	}
	if slices.Contains(fixture.failsIn, ver) {
		compareFailures(t, terragrunt, rootdir, fixture.env, false)
		return
	}

	modules := map[project.Path]*tg.Module{}
	if fixture.env.Vars == nil && fixture.env.Features == nil {
		scanned, err := tg.ScanModules(rootdir, project.NewPath("/"), false)
		assert.NoError(t, err, "scanning with the extractor")
		for _, mod := range scanned {
			modules[mod.Path] = mod
		}
	} else {
		for _, dir := range configDirs(t, rootdir) {
			mod, isModule, err := tg.LoadModuleWithEnv(rootdir, dir, "terragrunt.hcl", false, fixture.env)
			assert.NoError(t, err, "loading %s with the extractor", dir)
			if isModule {
				modules[dir] = mod
			}
		}
	}

	// The checks report every difference, not only the first one.
	check := assert.New(t, assert.Err)

	for _, dir := range configDirs(t, rootdir) {
		unit := renderUnit(t, terragrunt, rootdir, dir, fixture.env)
		mod, isModule := modules[dir]
		check.IsTrue(unit.source != "" || !isModule,
			"%s: Terragrunt has no source, the extractor has the module %+v", dir, mod)
		check.IsTrue(unit.source == "" || isModule,
			"%s: Terragrunt has the source %q, the extractor has no module", dir, unit.source)
		if unit.source == "" || !isModule {
			continue
		}

		check.EqualStrings(unit.source, mod.Source, "%s: source (Terragrunt, extractor)", dir)
		diff := cmp.Diff(unit.dependencyBlocks.Strings(), mod.DependencyBlocks.Strings())
		check.EqualStrings("", diff, "%s: dependency blocks (-Terragrunt +extractor)", dir)
		diff = cmp.Diff(unit.after.Strings(), mod.After.Strings())
		check.EqualStrings("", diff, "%s: dependencies (-Terragrunt +extractor)", dir)
		for _, file := range unit.varFiles {
			check.IsTrue(triggers(mod, file),
				"%s: Terragrunt passes the var file %s, the extractor only has %v", dir, file, mod.DependsOn)
		}
	}

	if olderThan(t, ver, terragruntReportsReads) {
		return
	}

	var reported project.Paths
	for dir, files := range findReads(t, terragrunt, rootdir, fixture.env) {
		mod, isModule := modules[dir]
		if !isModule {
			continue
		}
		for _, file := range files {
			if file == mod.ConfigFile || inLocalSource(mod, file) {
				continue
			}
			reported = append(reported, file)
			check.IsTrue(triggers(mod, file),
				"%s: Terragrunt reads %s, the extractor only has %v", dir, file, mod.DependsOn)
		}
	}
	for _, read := range fixture.reads {
		check.IsTrue(slices.Contains(reported, project.NewPath(read)),
			"Terragrunt does not report %s as read, only %v", read, reported)
	}
}

// compareFailures checks that Terragrunt fails to render each unit of the
// project at rootdir. If extractorFails is set, the extractor must fail to
// load each unit too. Otherwise it must load each unit, as other Terragrunt
// versions render it.
func compareFailures(t *testing.T, terragrunt, rootdir string, env tg.Env, extractorFails bool) {
	t.Helper()
	dirs := configDirs(t, rootdir)
	assert.IsTrue(t, len(dirs) > 0, "the fixture has no unit")
	for _, dir := range dirs {
		absdir := project.AbsPath(rootdir, dir.String())
		stdout, _, err := execTerragrunt(t, terragrunt, absdir, env, "render", "--json")
		// A Terragrunt that panics in a goroutine can exit with 0, and
		// then prints nothing.
		assert.IsTrue(t, err != nil || len(bytes.TrimSpace(stdout)) == 0,
			"%s: Terragrunt renders the unit, the fixture expects it to fail", dir)

		fname := "terragrunt.hcl"
		if _, err := os.Stat(filepath.Join(absdir, fname)); err != nil {
			fname = "terragrunt.hcl.json"
		}
		_, _, err = tg.LoadModuleWithEnv(rootdir, dir, fname, false, env)
		if extractorFails {
			assert.Error(t, err, "%s: Terragrunt fails to render the unit, the extractor loads it", dir)
		} else {
			assert.NoError(t, err, "%s: other Terragrunt versions render the unit, the extractor fails", dir)
		}
	}
}

// triggers tells if a change of the file marks the module as changed: the
// module depends on the file, or on a directory that the file is in.
func triggers(mod *tg.Module, file project.Path) bool {
	for _, dep := range mod.DependsOn {
		if dep == file || file.HasDirPrefix(dep.String()) {
			return true
		}
	}
	return false
}

// inLocalSource tells if the file is in the local source of the module.
// Terragrunt reports the files of a local source as read, since version
// 1.2.4. Terramate tracks a local source as a Terraform module instead.
func inLocalSource(mod *tg.Module, file project.Path) bool {
	if !(tf.Module{Source: mod.Source}).IsLocal() {
		return false
	}
	return file.HasDirPrefix(mod.Path.Join(mod.Source).String())
}

// configDirs returns the directories of rootdir that have a Terragrunt
// configuration.
func configDirs(t *testing.T, rootdir string) project.Paths {
	t.Helper()
	var dirs project.Paths
	err := filepath.WalkDir(rootdir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == ".git" {
			return filepath.SkipDir
		}
		if entry.Name() == "terragrunt.hcl" || entry.Name() == "terragrunt.hcl.json" {
			dirs = append(dirs, project.PrjAbsPath(rootdir, filepath.Dir(path)))
		}
		return nil
	})
	assert.NoError(t, err, "finding the configurations of the fixture")
	return dirs
}

// renderUnit returns what the render command of Terragrunt says about the
// unit at dir.
func renderUnit(t *testing.T, terragrunt, rootdir string, dir project.Path, env tg.Env) terragruntUnit {
	t.Helper()

	absdir := project.AbsPath(rootdir, dir.String())
	out := runTerragrunt(t, terragrunt, absdir, env, "render", "--json")

	var rendered struct {
		Terraform *struct {
			Source         *string `json:"source"`
			ExtraArguments map[string]struct {
				Arguments        []string `json:"arguments"`
				RequiredVarFiles []string `json:"required_var_files"`
				OptionalVarFiles []string `json:"optional_var_files"`
			} `json:"extra_arguments"`
		} `json:"terraform"`
		Dependency map[string]struct {
			ConfigPath *string `json:"config_path"`
			Enabled    *bool   `json:"enabled"`
		} `json:"dependency"`
		Dependencies *struct {
			Paths []string `json:"paths"`
		} `json:"dependencies"`
	}
	assert.NoError(t, json.Unmarshal(out, &rendered), "parsing the rendered unit %s: %s", dir, out)

	// A path of the unit is relative to its directory.
	prjPath := func(path string) project.Path {
		if !filepath.IsAbs(path) {
			path = filepath.Join(absdir, path)
		}
		return project.PrjAbsPath(rootdir, filepath.Clean(path))
	}

	var unit terragruntUnit
	if rendered.Terraform != nil {
		if rendered.Terraform.Source != nil {
			unit.source = *rendered.Terraform.Source
		}
		for _, args := range rendered.Terraform.ExtraArguments {
			for _, file := range slices.Concat(args.RequiredVarFiles, args.OptionalVarFiles) {
				unit.varFiles = append(unit.varFiles, prjPath(file))
			}
			for _, arg := range args.Arguments {
				if file, ok := strings.CutPrefix(arg, "-var-file="); ok {
					unit.varFiles = append(unit.varFiles, prjPath(file))
				}
			}
		}
	}

	// Terramate makes a local source that is an absolute path relative to
	// the module.
	if filepath.IsAbs(unit.source) {
		rel, err := filepath.Rel(absdir, filepath.Clean(unit.source))
		assert.NoError(t, err)
		unit.source = rel
	}

	for _, dep := range rendered.Dependency {
		// A dependency whose config_path is null is no dependency, as
		// Terragrunt before 1.2.4 renders it. Since 1.2.4 it rejects it.
		if (dep.Enabled != nil && !*dep.Enabled) || dep.ConfigPath == nil {
			continue
		}
		unit.dependencyBlocks = append(unit.dependencyBlocks, prjPath(*dep.ConfigPath))
	}
	unit.after = slices.Clone(unit.dependencyBlocks)
	if rendered.Dependencies != nil {
		for _, path := range rendered.Dependencies.Paths {
			unit.after = append(unit.after, prjPath(path))
		}
	}

	unit.dependencyBlocks = sortedPaths(unit.dependencyBlocks)
	unit.after = sortedPaths(unit.after)
	unit.varFiles = sortedPaths(unit.varFiles)
	return unit
}

// findReads returns the files that each unit of rootdir reads, as the find
// command of Terragrunt reports them.
func findReads(t *testing.T, terragrunt, rootdir string, env tg.Env) map[project.Path]project.Paths {
	t.Helper()

	out := runTerragrunt(t, terragrunt, rootdir, env, "find", "--json", "--reading")
	var found []struct {
		Path    string   `json:"path"`
		Reading []string `json:"reading"`
	}
	assert.NoError(t, json.Unmarshal(out, &found), "parsing the found units: %s", out)

	// The paths are relative to the directory of the command.
	prjPath := func(path string) project.Path {
		if !filepath.IsAbs(path) {
			path = filepath.Join(rootdir, path)
		}
		return project.PrjAbsPath(rootdir, filepath.Clean(path))
	}

	reads := map[project.Path]project.Paths{}
	for _, unit := range found {
		for _, file := range unit.Reading {
			dir := prjPath(unit.Path)
			reads[dir] = append(reads[dir], prjPath(file))
		}
	}
	return reads
}

// runTerragrunt runs a Terragrunt command in dir and returns what it prints.
func runTerragrunt(t *testing.T, terragrunt, dir string, env tg.Env, args ...string) []byte {
	t.Helper()
	stdout, stderr, err := execTerragrunt(t, terragrunt, dir, env, args...)
	assert.NoError(t, err, "%s %s in %s:\n%s", filepath.Base(terragrunt), strings.Join(args, " "), dir, stderr)
	return stdout
}

// execTerragrunt runs a Terragrunt command in dir, in the environment and
// with the feature flags of env, and returns what it prints to stdout and to
// stderr.
func execTerragrunt(t *testing.T, terragrunt, dir string, env tg.Env, args ...string) ([]byte, string, error) {
	t.Helper()

	args = slices.Clone(args)
	for _, flag := range env.Features {
		args = append(args, "--feature", flag)
	}

	ctx, cancel := context.WithTimeout(context.Background(), terragruntTimeout)
	defer cancel()

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, terragrunt, args...)
	cmd.Dir = dir
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	// The settings of the environment must not change what Terragrunt
	// reports.
	for _, env := range os.Environ() {
		if !strings.HasPrefix(env, "TG_") && !strings.HasPrefix(env, "TERRAGRUNT_") {
			cmd.Env = append(cmd.Env, env)
		}
	}
	cmd.Env = append(cmd.Env, "TG_NON_INTERACTIVE=true", "TG_NO_COLOR=true", "TG_LOG_LEVEL=error")
	for name, val := range env.Vars {
		cmd.Env = append(cmd.Env, name+"="+val)
	}

	err := cmd.Run()
	assert.NoError(t, ctx.Err(), "%s %s in %s", filepath.Base(terragrunt), strings.Join(args, " "), dir)
	return stdout.Bytes(), stderr.String(), err
}

// terragruntVersions returns the Terragrunt versions that the extractor is
// verified against.
func terragruntVersions(t *testing.T) []string {
	t.Helper()

	file, err := os.Open(terragruntVersionsFile)
	assert.NoError(t, err)
	defer func() { assert.NoError(t, file.Close()) }()

	var versions []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if !slices.Contains(versions, fields[0]) {
			versions = append(versions, fields[0])
		}
	}
	assert.NoError(t, scanner.Err())
	assert.IsTrue(t, len(versions) > 0, "no Terragrunt version in %s", terragruntVersionsFile)
	return versions
}

// terragruntBinary returns the path of the Terragrunt binary of a version.
// The test is skipped if it cannot run, or fails if the conformance suite is
// required.
func terragruntBinary(t *testing.T, ver string) string {
	t.Helper()

	cannotRun := func(format string, args ...any) {
		t.Helper()
		if os.Getenv(terragruntRequiredEnv) != "" {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}

	dir := os.Getenv(terragruntBinariesEnv)
	if dir == "" {
		cannotRun("%s is not set. Install the Terragrunt versions with "+
			"./hack/install-terragrunt-versions.sh <directory> and set it to the directory",
			terragruntBinariesEnv)
	}
	terragrunt, err := filepath.Abs(filepath.Join(dir, "terragrunt-"+ver))
	assert.NoError(t, err)
	if _, err := os.Stat(terragrunt); err != nil {
		cannotRun("Terragrunt %s is not installed: %v. Install it with "+
			"./hack/install-terragrunt-versions.sh %s", ver, err, dir)
	}

	// The render command of Terragrunt asks OpenTofu or Terraform for its
	// version.
	_, tofuErr := exec.LookPath("tofu")
	_, terraformErr := exec.LookPath("terraform")
	if tofuErr != nil && terraformErr != nil {
		cannotRun("Terragrunt needs tofu or terraform, and none is installed")
	}
	return terragrunt
}

// olderThan tells if the version ver is older than the version other.
func olderThan(t *testing.T, ver, other string) bool {
	t.Helper()
	v, err := version.NewVersion(ver)
	assert.NoError(t, err)
	o, err := version.NewVersion(other)
	assert.NoError(t, err)
	return v.LessThan(o)
}

func sortedPaths(paths project.Paths) project.Paths {
	paths.Sort()
	return slices.Compact(paths)
}
