// TERRAMATE: GENERATED AUTOMATICALLY DO NOT EDIT

resource "local_file" "extract" {
  content = <<-EOT
package extract // import "github.com/terramate-io/terramate/tg/internal/extract"

Package extract reads the facts that Terramate needs from Terragrunt
configurations, without the Terragrunt library.

The facts are: whether a configuration is a module, the source of the module,
the modules it depends on, and the files it includes and reads. Everything
else in a configuration is ignored, so a construct that one Terragrunt version
accepts and another rejects does not matter, unless one of the facts depends on
it.

Expressions are evaluated only when a fact needs them. An expression that cannot
be evaluated (for example because it uses the outputs of a dependency) is an
unknown value, and is an error only when a fact depends on it.

var DefaultConfigNames = []string{ ... }
type Extractor struct{ ... }
    func New() *Extractor
type Facts struct{ ... }
type Undetermined struct{ ... }
EOT

  filename = "${path.module}/mock-extract.ignore"
}
