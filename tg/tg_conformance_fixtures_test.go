// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg_test

import (
	"strings"
	"testing"

	"github.com/madlambda/spells/assert"

	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/test/sandbox"
	"github.com/terramate-io/terramate/tg"
)

// TestExtractorOnTheConformanceFixtures checks the facts of the projects
// that the Terragrunt conformance suite compared with Terragrunt, where no
// other case checks them. The expectations were verified once against
// Terragrunt 1.2.4. Where they differ from what Terragrunt does, the case
// tells why.
func TestExtractorOnTheConformanceFixtures(t *testing.T) {
	t.Parallel()
	for _, tc := range conformanceFixtureTestcases() {
		runScanTestcase(t, tc)
	}
}

func conformanceFixtureTestcases() []testcase {
	return []testcase{
		{
			// A configuration is a module if it has a source: a remote one, a
			// relative one, or an absolute one, which is made relative to the
			// module. Without a terraform block or without a source, it is none.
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/absolute"),
						Source:     "../modules/local",
						ConfigFile: project.NewPath("/absolute/terragrunt.hcl"),
					},
					{
						Path:       project.NewPath("/local"),
						Source:     "../modules/local",
						ConfigFile: project.NewPath("/local/terragrunt.hcl"),
					},
					module("/remote"),
				},
			},
		},
		{
			// A dependency block is disabled by enabled = false, also through a
			// local. A path of dependencies.paths that a dependency block has too
			// orders the module once.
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
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl"),
						After:            paths("/db", "/dns", "/queue", "/vpc"),
						DependencyBlocks: paths("/queue", "/vpc"),
						DependsOn:        paths("/queue", "/vpc"),
					},
					module("/cache"),
					module("/db"),
					module("/dns"),
					module("/mail"),
					module("/queue"),
					module("/vpc"),
				},
			},
		},
		{
			// The path functions of an included file refer to the file, to the
			// unit or to the original unit, in the source, a dependency block and
			// dependencies.paths, and the unit adds its own dependency block.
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
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/envs/dev/app"),
						Source:           "https://some.etc/envs/dev/app",
						ConfigFile:       project.NewPath("/envs/dev/app/terragrunt.hcl"),
						After:            paths("/envs/dev/db", "/envs/dev/sibling", "/network", "/shared", "/vpc"),
						DependencyBlocks: paths("/envs/dev/db", "/vpc"),
						DependsOn:        paths("/envs/dev/db", "/root.hcl", "/vpc"),
					},
					module("/envs/dev/db"),
					module("/envs/dev/sibling"),
					module("/network"),
					module("/shared"),
					module("/vpc"),
				},
			},
		},
		{
			// A shallow merge replaces the dependency blocks and the
			// extra_arguments blocks of the same name, dependencies and the
			// source, and keeps the others of the include.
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
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/root",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl"),
						After:            paths("/cache", "/db", "/network", "/shared"),
						DependencyBlocks: paths("/db", "/network"),
						DependsOn:        paths("/app/app.tfvars", "/db", "/network", "/root.hcl", "/root.tfvars"),
					},
					module("/cache"),
					module("/db"),
					{
						Path:             project.NewPath("/keeps"),
						Source:           "https://some.etc/keeps",
						ConfigFile:       project.NewPath("/keeps/terragrunt.hcl"),
						After:            paths("/db", "/shared", "/vpc"),
						DependencyBlocks: paths("/db", "/vpc"),
						DependsOn:        paths("/common.tfvars", "/db", "/root.hcl", "/root.tfvars", "/vpc"),
					},
					module("/network"),
					module("/shared"),
					module("/vpc"),
				},
			},
		},
		{
			// A deep merge merges the dependency blocks, dependencies and the
			// extra_arguments of the same name. The unit can refer to the locals
			// of the exposed include.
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
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/app",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl"),
						After:            paths("/cache", "/db", "/shared"),
						DependencyBlocks: paths("/db"),
						DependsOn:        paths("/app/app.tfvars", "/db", "/root.hcl"),
					},
					module("/cache"),
					module("/db"),
					module("/network"),
					module("/shared"),
					module("/vpc"),
				},
			},
		},
		{
			// A later include overrides an earlier one in a shallow and in a deep
			// merge, and an include that is not merged adds nothing but its file.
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
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/second",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl"),
						After:            paths("/cache", "/network", "/shared"),
						DependencyBlocks: paths("/network"),
						DependsOn:        paths("/first.hcl", "/ignored.hcl", "/network", "/second.hcl"),
					},
					module("/cache"),
					{
						Path:             project.NewPath("/deep"),
						Source:           "https://some.etc/second",
						ConfigFile:       project.NewPath("/deep/terragrunt.hcl"),
						After:            paths("/cache", "/network", "/shared"),
						DependencyBlocks: paths("/network"),
						DependsOn:        paths("/first.hcl", "/network", "/second.hcl"),
					},
					module("/ignored"),
					module("/network"),
					module("/shared"),
					module("/vpc"),
				},
			},
		},
		{
			// The configurations, the files, the templates, the var files and the
			// marks that the locals read are triggers, also the ones that do not
			// exist, and the source is built from the configurations that they read.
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/dev/eu-central-1/fallback/prj",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/app/encoded.bin", "/app/encoded.txt", "/app/marked.txt", "/app/maybe.txt", "/app/tpl.tftpl", "/app/tpl.txt", "/app/vars.tfvars", "/data.txt", "/env.hcl", "/missing.hcl", "/region.hcl"),
					},
				},
			},
		},
		{
			// The unit has the feature flags of its included files, its own
			// defaults win, and they select the configuration that it reads.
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/units/app"),
						Source:     "https://some.etc/prj/app",
						ConfigFile: project.NewPath("/units/app/terragrunt.hcl"),
						DependsOn:  paths("/config/app.hcl", "/root.hcl"),
					},
				},
			},
		},
		{
			// Terragrunt 0.91.3 and earlier evaluate the variable feature of every
			// file with the feature flags of the unit over the file's own. Later
			// versions evaluate it with the flags of the file. The extractor tracks
			// the var files of both.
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/units/exposed"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/exposed/terragrunt.hcl"),
						DependsOn:  paths("/root.hcl", "/x-a.tfvars", "/x-b.tfvars"),
					},
					{
						Path:       project.NewPath("/units/include-only"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/include-only/terragrunt.hcl"),
						DependsOn:  paths("/root.hcl", "/x-a.tfvars"),
					},
					{
						Path:       project.NewPath("/units/read"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/read/terragrunt.hcl"),
						DependsOn:  paths("/units/read/other.hcl", "/x-b.tfvars", "/x-u.tfvars"),
					},
					{
						Path:       project.NewPath("/units/shallow"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/shallow/terragrunt.hcl"),
						DependsOn:  paths("/root.hcl", "/x-a.tfvars", "/x-b.tfvars"),
					},
					{
						Path:       project.NewPath("/units/unit-only"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/unit-only/terragrunt.hcl"),
						DependsOn:  paths("/no-flag.hcl", "/x-b.tfvars", "/x-none.tfvars"),
					},
				},
			},
		},
		{
			// The feature flags of the unit that Terragrunt 0.91.3 and earlier take
			// for the other files are the ones of the unit with the ones of the
			// files that it merges: its own win, and the ones of a later include win
			// over the ones of an earlier one. The ones of an include that is not
			// merged do not count. The extractor tracks the var files of all
			// versions.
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/units/deep-read"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/deep-read/terragrunt.hcl"),
						DependsOn:  paths("/flags.hcl", "/other.hcl", "/x-b.tfvars", "/x-u.tfvars"),
					},
					{
						Path:       project.NewPath("/units/first-include"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/first-include/terragrunt.hcl"),
						DependsOn:  paths("/flags.hcl", "/no-flag.hcl", "/x-none.tfvars", "/x-u.tfvars"),
					},
					{
						Path:       project.NewPath("/units/later-include-wins"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/later-include-wins/terragrunt.hcl"),
						DependsOn:  paths("/flags.hcl", "/root.hcl", "/x-a.tfvars", "/x-u.tfvars"),
					},
					{
						Path:       project.NewPath("/units/not-merged"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/not-merged/terragrunt.hcl"),
						DependsOn:  paths("/flags.hcl", "/other.hcl", "/x-b.tfvars"),
					},
					{
						Path:       project.NewPath("/units/own-wins"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/own-wins/terragrunt.hcl"),
						DependsOn:  paths("/flags.hcl", "/root.hcl", "/x-a.tfvars", "/x-v.tfvars"),
					},
					{
						Path:       project.NewPath("/units/read"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/read/terragrunt.hcl"),
						DependsOn:  paths("/flags.hcl", "/other.hcl", "/x-b.tfvars", "/x-u.tfvars"),
					},
					{
						Path:       project.NewPath("/units/second-include"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/second-include/terragrunt.hcl"),
						DependsOn:  paths("/flags.hcl", "/no-flag.hcl", "/x-none.tfvars", "/x-u.tfvars"),
					},
				},
			},
		},
		{
			// Terragrunt 0.91.3 and earlier take the feature flags of the unit from
			// a first parse of it, so a file that an include block reads has the
			// flags of the includes that follow too. The extractor tracks the files
			// of all versions.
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/units/flags-first"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/flags-first/terragrunt.hcl"),
						DependsOn:  paths("/flags.hcl", "/path.hcl", "/root-b.hcl", "/root-u.hcl", "/x-b.tfvars", "/x-u.tfvars"),
					},
					{
						Path:       project.NewPath("/units/flags-last"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/flags-last/terragrunt.hcl"),
						DependsOn:  paths("/flags.hcl", "/path.hcl", "/root-b.hcl", "/root-u.hcl", "/x-b.tfvars", "/x-u.tfvars"),
					},
				},
			},
		},
		{
			// Terragrunt 1.2.4 evaluates a deep merged included file with its own
			// feature flags. Terragrunt 0.91.3 and earlier take the ones of the
			// unit. The extractor tracks the var files of both.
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/units/deep"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/units/deep/terragrunt.hcl"),
						DependsOn:  paths("/root.hcl", "/x-a.tfvars", "/x-b.tfvars"),
					},
				},
			},
		},
		{
			// A source built by a template depends on the template and on the
			// file that it reads.
			name: "template that reads a file",
			layout: []string{
				`f:units/app/tpl.tftpl:${name}-${trimspace(file("data.txt"))}`,
				`f:units/app/data.txt:data`,
				`f:units/app/terragrunt.hcl:terraform {
  source = "https://some.etc/${templatefile("tpl.tftpl", { name = "prj" })}"
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/units/app"),
						Source:     "https://some.etc/prj-data",
						ConfigFile: project.NewPath("/units/app/terragrunt.hcl"),
						DependsOn:  paths("/units/app/data.txt", "/units/app/tpl.tftpl"),
					},
				},
			},
		},
		{
			// A template that renders another template depends on both and on
			// the files that they read.
			name: "templates that read files",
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/units/app"),
						Source:     "https://some.etc/prj-inner-outer",
						ConfigFile: project.NewPath("/units/app/terragrunt.hcl"),
						DependsOn:  paths("/units/app/inner.tftpl", "/units/app/inner.txt", "/units/app/outer.tftpl", "/units/app/outer.txt"),
					},
				},
			},
		},
		{
			// The Terragrunt versions have different default retryable errors, so
			// each reads another var file. The extractor tracks the var files of
			// all versions.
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/vars/14.tfvars", "/vars/15.tfvars", "/vars/30.tfvars"),
					},
				},
			},
		},
		{
			// Terragrunt runs the commands, also where no fact needs them, and so
			// does the extractor: it reads the files of prod.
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/cfg/prod.hcl", "/data/prod.txt", "/prod.hcl", "/vars/prod.tfvars"),
					},
				},
			},
		},
		{
			// The values of the functions are the ones of Terragrunt, also of a
			// command that run_cmd runs.
			name: "values of functions",
			layout: []string{
				`f:env/app/terragrunt.hcl:feature "tier" {
  default = "basic"
}

locals {
  name    = "prj"
  full    = "${local.name}-${feature.tier.value}"
  command = run_cmd("--terragrunt-quiet", "echo", "from-command")
  env     = get_env("` + unsetEnvVar + `", "from-default")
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/env/app"),
						Source:     "https://some.etc/prj-basic/from-command/from-default/env/app/2",
						ConfigFile: project.NewPath("/env/app/terragrunt.hcl"),
						After:      paths("/network", "/shared"),
					},
					module("/network"),
					module("/shared"),
				},
			},
		},
		{
			// The values of the other functions are the ones of Terragrunt.
			name: "values of functions without a command",
			layout: []string{
				`f:env/app/terragrunt.hcl:feature "tier" {
  default = "basic"
}

locals {
  name    = "prj"
  full    = "${local.name}-${feature.tier.value}"
  env     = get_env("` + unsetEnvVar + `", "from-default")
  dirs    = split("/", get_path_from_repo_root())
  merged  = merge({ a = "1" }, { b = "2" })
}

terraform {
  source = "https://some.etc/${local.full}/${local.env}/${local.dirs[0]}/${basename(get_terragrunt_dir())}/${local.merged.b}"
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/env/app"),
						Source:     "https://some.etc/prj-basic/from-default/env/app/2",
						ConfigFile: project.NewPath("/env/app/terragrunt.hcl"),
						After:      paths("/network", "/shared"),
					},
					module("/network"),
					module("/shared"),
				},
			},
		},
		{
			// A configuration in the JSON syntax has the facts of the HCL syntax,
			// with a labeled include and with an include without label.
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
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl.json"),
						After:            paths("/db", "/shared", "/vpc"),
						DependencyBlocks: paths("/vpc"),
						DependsOn:        paths("/common.tfvars", "/root.hcl", "/vpc"),
					},
					{
						Path:       project.NewPath("/bare"),
						Source:     "https://some.etc/bare",
						ConfigFile: project.NewPath("/bare/terragrunt.hcl.json"),
						After:      paths("/shared"),
						DependsOn:  paths("/root.hcl"),
					},
					module("/cache"),
					module("/db"),
					module("/shared"),
					module("/vpc"),
				},
			},
		},
		{
			// An attribute that is null is not set: a source that is null is no
			// source, or the one of the include, and a dependency whose enabled is
			// null is enabled.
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
			want: want{
				modules: tg.Modules{
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl"),
						After:            paths("/db"),
						DependencyBlocks: paths("/db"),
						DependsOn:        paths("/db"),
					},
					module("/db"),
					{
						Path:       project.NewPath("/inherits"),
						Source:     "https://some.etc/root",
						ConfigFile: project.NewPath("/inherits/terragrunt.hcl"),
						DependsOn:  paths("/root.hcl"),
					},
				},
			},
		},
		{
			// Terragrunt evaluates the hooks of a unit, whatever uses them, and
			// fails on a value that fails.
			name: "hook that fails",
			layout: []string{
				`f:hook/terragrunt.hcl:terraform {
  source = "https://some.etc/prj"

  before_hook "a" {
    commands = ["plan"]
    execute  = [file("missing.txt")]
  }
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			// read_terragrunt_config fails on a configuration whose include has a
			// local that fails, so try takes the fallback. The file that is
			// missing is a trigger: once it exists, the configuration is read.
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/fallback",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/cfg/cfg.hcl", "/incl/locals.hcl", "/incl/missing.txt"),
					},
				},
			},
		},
		{
			// A block that sets config_path to null and disables itself is no
			// dependency, and a deep merge keeps the path of the include in a
			// configuration that is read.
			name: "disabled dependency that sets config_path to null in a deep merge",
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/root.hcl"),
					},
					module("/db"),
					{
						Path:       project.NewPath("/reader"),
						Source:     "https://some.etc/../db",
						ConfigFile: project.NewPath("/reader/terragrunt.hcl"),
						DependsOn:  paths("/cfg/app.hcl", "/root.hcl"),
					},
				},
			},
		},
		{
			// Terragrunt fails on a configuration that reads itself.
			name: "source that depends on a configuration that reads itself",
			layout: []string{
				`f:self/terragrunt.hcl:locals {
  name = "self"
  self = read_terragrunt_config("terragrunt.hcl")
}

terraform {
  source = "https://some.etc/${local.self.locals.name}"
}
`,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			// In the locals, the variable of the for expression hides local, so the
			// first argument of try fails and the fallback is read.
			name: "try in a for expression whose variable is named like a configuration variable",
			layout: []string{
				`f:app/fallback.txt:fallback`,
				`f:app/terragrunt.hcl:` + prjSource + `
locals {
  name = "a"
  docs = [for local in [1] : try(local.name, file("fallback.txt"))]
}
`,
			},
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/app"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/app/terragrunt.hcl"),
						DependsOn:  paths("/app/fallback.txt"),
					},
				},
			},
		},
		{
			// try takes the fallback of a configuration read that fails to load
			// its includes, and the files that the read loads are triggers.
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/broken"),
						Source:     "https://some.etc/fallback",
						ConfigFile: project.NewPath("/broken/terragrunt.hcl"),
						DependsOn:  paths("/shared/base.hcl", "/shared/broken.hcl", "/shared/broken/cfg.hcl"),
					},
					{
						Path:       project.NewPath("/feature"),
						Source:     "https://some.etc/fallback",
						ConfigFile: project.NewPath("/feature/terragrunt.hcl"),
						DependsOn:  paths("/shared/feature.hcl", "/shared/feature/cfg.hcl"),
					},
					{
						Path:       project.NewPath("/missing"),
						Source:     "https://some.etc/fallback",
						ConfigFile: project.NewPath("/missing/terragrunt.hcl"),
						DependsOn:  paths("/shared/base.hcl", "/shared/missing.hcl", "/shared/missing/cfg.hcl"),
					},
					{
						Path:       project.NewPath("/nested"),
						Source:     "https://some.etc/fallback",
						ConfigFile: project.NewPath("/nested/terragrunt.hcl"),
						DependsOn:  paths("/shared/base.hcl", "/shared/nested.hcl", "/shared/nested/cfg.hcl"),
					},
				},
			},
		},
		{
			// The autoinclude files are not read, as Terragrunt Stacks, which
			// generate them, are not supported: the facts are the ones of the
			// configurations without them. Terragrunt 1.2.4 merges them.
			name: "autoinclude files",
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/api"),
						Source:     "https://some.etc/eu",
						ConfigFile: project.NewPath("/api/terragrunt.hcl"),
						DependsOn:  paths("/shared/common.hcl"),
					},
					{
						Path:             project.NewPath("/app"),
						Source:           "https://some.etc/prj",
						ConfigFile:       project.NewPath("/app/terragrunt.hcl"),
						After:            paths("/cache", "/db"),
						DependencyBlocks: paths("/cache", "/db"),
						DependsOn:        paths("/cache", "/db"),
					},
					module("/cache"),
					module("/db"),
					module("/net"),
					module("/over"),
					module("/vpc"),
					{
						Path:       project.NewPath("/web"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/web/terragrunt.hcl"),
						DependsOn:  paths("/inc/root.hcl"),
					},
				},
			},
		},
		{
			// The inputs that only the autoinclude file of an exposed include
			// sets are not there, so a source that refers to them fails.
			// Terragrunt 1.2.4 merges the file.
			name: "autoinclude file of an exposed include",
			layout: []string{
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
				`f:exposed/terragrunt.hcl:include {
  path   = "../inc/root.hcl"
  expose = true
}

terraform {
  source = "https://some.etc/${include.inputs.tier}"
}
`,
				`f:net/terragrunt.hcl:` + prjSource,
			},
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			// The feature flags and the includes of an autoinclude file are not
			// read. Terragrunt 1.2.4 reads them.
			name: "autoinclude files with feature flags and includes",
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/feat"),
						Source:     "https://some.etc/none",
						ConfigFile: project.NewPath("/feat/terragrunt.hcl"),
					},
					{
						Path:       project.NewPath("/web"),
						Source:     "https://some.etc/prj",
						ConfigFile: project.NewPath("/web/terragrunt.hcl"),
						DependsOn:  paths("/inc/root.hcl"),
					},
				},
			},
		},
		{
			// The autoinclude file is not read, so the dependency that sets
			// config_path to null without disabling itself is an error.
			// Terragrunt 1.2.4 takes the block of the autoinclude file.
			name: "dependency set to null in a deep merge that an autoinclude file replaces",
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
			want: want{err: errors.E(tg.ErrParsing)},
		},
		{
			// The autoinclude file of a configuration that is read is not read,
			// so the configuration is read. Terragrunt 1.2.4 fails to read it and
			// takes the fallback.
			name: "configuration read in try that fails to load its autoinclude file",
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/missing"),
						Source:     "https://some.etc/new",
						ConfigFile: project.NewPath("/missing/terragrunt.hcl"),
						DependsOn:  paths("/shared/missing/cfg.hcl"),
					},
				},
			},
		},
		{
			// A value that fails in an autoinclude file does not fail, as the file
			// is not read. Terragrunt 1.2.4 fails.
			name: "source that fails in an autoinclude file",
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
			want: want{
				modules: tg.Modules{
					{
						Path:       project.NewPath("/include"),
						Source:     "https://some.etc/ok",
						ConfigFile: project.NewPath("/include/terragrunt.hcl"),
						DependsOn:  paths("/inc/root.hcl"),
					},
					{
						Path:       project.NewPath("/read"),
						Source:     "https://some.etc/ok",
						ConfigFile: project.NewPath("/read/terragrunt.hcl"),
						DependsOn:  paths("/cfg/cfg.hcl"),
					},
				},
			},
		},
	}
}

// TestExtractorOnTheConformanceFixturesWithFeatureFlags checks the files that
// the feature flags of TG_FEATURE and of the command line select in the
// projects of the Terragrunt conformance suite.
func TestExtractorOnTheConformanceFixturesWithFeatureFlags(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		layout        []string
		env           tg.Env
		wantDependsOn []string
	}{
		{
			// Terragrunt 0.82.0 first parses the unit with the feature flags of
			// TG_FEATURE and of the command line, later versions with the ones of the
			// command line only, so a file that an include block reads can select
			// another include, whose feature flags the unit then has for the files
			// that it reads. The extractor tracks the files of all versions.
			name: "feature flags that the unit merges with TG_FEATURE and the command line",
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
			env:           tg.Env{Vars: map[string]string{"TG_FEATURE": "x=c"}, Features: []string{"z=1"}},
			wantDependsOn: []string{"/other.hcl", "/path.hcl", "/root-b.hcl", "/root-c.hcl", "/x-b.tfvars", "/x-c.tfvars", "/x-o.tfvars"},
		},
		{
			// Terragrunt 0.82.0 merges the feature flags of --feature into the ones
			// of TG_FEATURE, later versions take only the ones of --feature, and
			// versions up to 0.91.3 evaluate an included file with the feature flags
			// of the unit. The extractor tracks the var files of all versions.
			name: "feature flags of the unit, TG_FEATURE and the command line in an included file",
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
			env:           tg.Env{Vars: map[string]string{"TG_FEATURE": "x=c"}, Features: []string{"y=d"}},
			wantDependsOn: []string{"/root.hcl", "/x-a-d.tfvars", "/x-b-d.tfvars", "/x-c-d.tfvars"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sandbox.New(t)
			s.BuildTree(tc.layout)
			mod, isModule, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/units/app"),
				"terragrunt.hcl", false, tc.env)
			assert.NoError(t, err)
			assert.IsTrue(t, isModule, "the configuration is a module")
			assert.EqualStrings(t, "https://some.etc/prj", mod.Source)
			assert.EqualStrings(t, strings.Join(tc.wantDependsOn, ","), strings.Join(mod.DependsOn.Strings(), ","))
			assert.EqualInts(t, 0, len(mod.UndeterminedReads), "undetermined reads: %+v", mod.UndeterminedReads)
		})
	}
}
