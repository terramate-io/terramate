// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

stack {
  name        = "package extract // import \"github.com/terramate-io/terramate/tg/internal/extract\""
  description = "package extract // import \"github.com/terramate-io/terramate/tg/internal/extract\"\n\nPackage extract reads the facts that Terramate needs from Terragrunt\nconfigurations, without the Terragrunt library.\n\nThe facts are: whether a configuration is a module, the source of the module,\nthe modules it depends on, and the files it includes and reads. Everything\nelse in a configuration is ignored, so a construct that one Terragrunt version\naccepts and another rejects does not matter, unless one of the facts depends on\nit.\n\nExpressions are evaluated only when a fact needs them. An expression that cannot\nbe evaluated (for example because it uses the outputs of a dependency) is an\nunknown value, and is an error only when a fact depends on it.\n\nvar DefaultConfigNames = []string{ ... }\ntype Extractor struct{ ... }\n    func New() *Extractor\ntype Facts struct{ ... }\ntype Undetermined struct{ ... }"
  tags        = ["extract", "golang", "internal", "tg"]
  id          = "e45da85a-3004-4fe3-8c8c-77f8758a0516"
}
