# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## Versioning

This Solution adheres to the principles of [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Given a version number `MAJOR.MINOR.PATCH`, we increment the:

1. `MAJOR` version when we make incompatible changes,
2. `MINOR` version when we add functionality in a backward compatible manner, and
3. `PATCH` version when we make backward compatible bug fixes.

### Backward compatibility in `0.0.z` and `0.y.z` version

- Backward compatibility in versions `0.0.z` is **not guaranteed** when `z` is increased.
- Backward compatibility in versions `0.y.z` is **not guaranteed** when `y` is increased.

## Unreleased

This release has breaking changes, see **Changed**.

### Added

- Add support for newer Terragrunt versions. Terragrunt configurations are evaluated as the latest Terragrunt version (v1.2.4) evaluates them. v0.17.4 evaluated them as Terragrunt v0.82.0.
- Add change detection for more files that Terragrunt modules read:
  - Var files of `extra_arguments`, files read with any file function or `sops_decrypt_file()`, and files marked with `mark_as_read()`.
    The var files are the ones of `required_var_files` and `optional_var_files`, whatever `commands` the block is for.
    A `-var-file` flag in `arguments` is not tracked: pass the file with `required_var_files` or `optional_var_files` instead, which Terragrunt passes to OpenTofu and Terraform the same way.
  - The directories that `fileset()` selects files in.
  - Files that a module looks for and that do not exist yet.
- Add reading Terragrunt configurations in the environment that `terramate run` runs Terragrunt with.
  - This covers `terramate.config.run.env`, `TG_FEATURE`, `TG_SOURCE` and `TG_SOURCE_MAP`.
  - A module of a stack is read once, in the environment of the stack. `terramate.config.run.env` is only evaluated when the module reads a variable that it sets.
    A module that fails in that environment, or a `run.env` that it reads and that fails to evaluate, is an error.
    A failing configuration that another module includes is only taken as a part of that module if both read the same values of the variables that they read.
- Add a warning when `TG_CONFIG` or `TERRAGRUNT_CONFIG` makes Terragrunt read another file than `terragrunt.hcl`.
- Add the repeatable flag `--terragrunt-feature=NAME=VALUE` to set a Terragrunt feature flag for change detection and the dependency filters.
  It is available in `list`, `run`, `script run`, `script info`, `trigger`, `debug show metadata`, `debug show globals`, `debug show generate-origins` and `debug show runtime-env`.
  - Each flag takes one `NAME=VALUE`, as the `--feature` flag of Terragrunt does. Repeat it to set several feature flags. An invalid flag fails the command, also without `--changed`.
  - A feature flag takes the value of `--terragrunt-feature`, otherwise the one of `TERRAGRUNT_FEATURE` or `TG_FEATURE` in the environment of the stack (`TERRAGRUNT_FEATURE` wins), otherwise the `default` of its `feature` block.
    Unlike Terragrunt, which ignores `TG_FEATURE` when `--feature` is given, `TG_FEATURE` still sets the feature flags that `--terragrunt-feature` does not set.
    `TG_FEATURE` and `TERRAGRUNT_FEATURE` are only read when a module evaluates a feature flag. Then a value that is not a list of `NAME=VALUE` pairs is an error,
    and so is a value that is not a bool for a flag whose `default` is a bool, if it is the value that the flag takes.

### Changed

- (**BREAKING CHANGE**) Replace the embedded Terragrunt library with Terramate's own reader of Terragrunt configurations.
  - Terramate decrypts no SOPS files and never runs the commands of `run_cmd()`. It calls AWS for `get_aws_account_id()` and the other `get_aws_*()` functions only when it needs the result.
    A value it cannot know is an error only if an `include`, a needed `dependency` or the source of a module uses it,
    or if change detection needs it for the path of a file that a module reads.
    A value on which Terragrunt fails, e.g. a local that reads a missing file, is an error, as before.
  - Change detection fails if a Terragrunt module reads a file whose path cannot be determined, e.g. `file("${dependency.vpc.outputs.name}.txt")`, instead of ignoring the read.
    All such reads of all stacks are reported together. Such a read in `inputs` passed `--changed` in v0.17.4.
    A known path whose file does not exist is not an error.
  - (**BREAKING CHANGE**) A value of a Terragrunt module that change detection does not support yet is an error, naming the value and asking to open an issue,
    if the source, an `include` path, a needed `dependency`, a var file or the path of a file that the module reads uses it.
    These are `get_terraform_command()`, `get_terraform_cli_args()`, `get_working_dir()`, `dependency.<name>.outputs`, `get_default_retryable_errors()`,
    `get_terraform_commands_that_need_vars()` and the other `get_terraform_commands_that_need_*()` functions, `sops_decrypt_file()`,
    `timestamp()`, `uuid()`, `bcrypt()` and `abspath()`. Their values are only known when Terragrunt runs, differ on each run, or depend on the directory Terragrunt runs in.
    They are fine elsewhere, e.g. in hooks, `extra_arguments.commands`, `skip` or plain values of `inputs`.
    v0.17.4 took `get_terraform_command()` as `""` and `get_terraform_cli_args()` as `[]`, e.g. `source = "../modules//${get_terraform_command()}"` as `../modules//`.
    `terramate create --all-terragrunt` does not need the source: it creates the stack of a module whose source uses such a value, also `dependency.<name>.outputs`, on which v0.17.4 failed.
    It fails if an `include` path or a dependency uses one, e.g. `get_terraform_command()` or `run_cmd()`, where v0.17.4 created the stacks.
  - `mark_glob_as_read()` fails change detection wherever a Terragrunt module calls it, also in a local that nothing uses, except in `inputs`, where it is ignored as before,
    with an error that names the call and asks to open an issue. The errors of all stacks are reported together.
    v0.17.4 failed with `There is no function named "mark_glob_as_read"` on the first module that called it outside of `inputs`, also in `terramate create --all-terragrunt`, which now creates the stacks.
  - (**BREAKING CHANGE**) Terramate never runs the command of `run_cmd()`. A fact that uses its output is an error, as for the values above.
    v0.17.4 ran the commands of all locals, also of the ones that nothing used.
  - `get_terragrunt_source_cli_flag()` returns the source that `TG_SOURCE` or `TERRAGRUNT_SOURCE` set, as in Terragrunt. v0.17.4 returned `""`.
  - Terramate does not assume IAM roles, e.g. of `iam_role` or `TG_IAM_ASSUME_ROLE`. The result of a `get_aws_*()` function is then not known,
    so a module whose source uses it fails to load. See [#2415](https://github.com/terramate-io/terramate/issues/2415).
  - A relative path in `file()` resolves against the directory of the file that contains the call, as in Terragrunt.
  - A `dependency` block that overrides an included block by name only counts with its own path.
  - A Terragrunt configuration that cannot be read is an error, unless a module includes it or reads it to load, directly or through a configuration that it reads to load.
  - `find_in_parent_folders()` also searches above the project root, as in Terragrunt. Files found there are not tracked and a warning is shown.
  - A `dependency` block that sets `config_path` to `null` without `enabled = false` in a module, a configuration with a `terraform` source, is an error that names the file and line, as in Terragrunt v1.2.4.
    This also fails `terramate create --all-terragrunt`. v0.17.4 ignored such a block and created the stacks.
- Change detection and the dependency flags of `list` and `run` no longer fail on a cycle of Terragrunt dependencies.
  `terramate create --all-terragrunt` still reports it.
- Hide the deprecation warnings and log messages of Terragrunt.
- Reduce the size of the `terramate` and `terramate-ls` binaries by about 24 MB each.
- `run --no-recursive` and `script run --no-recursive` load the configuration of all stacks, as the other ways of selecting stacks already do.
  An invalid `stack` block in any stack, e.g. a `watch` entry that is a directory, now fails them, also when it is not the stack in the current directory.
- `list --run-order` adds the stacks that the selected stacks want, through `stack.wants` and `stack.wanted_by`, as `run` runs them.
  `list --run-order --why` gives them the reason `stack is wanted by a selected stack`. `list` without `--run-order` does not add them.

### Fixed

- Fix every command running `tofu -version` at startup.
  This slowed down every command when the `tofu` binary found in `PATH` is slow to start, e.g. a version manager shim.
- Fix a crash when a Terragrunt module includes a file outside of the Terramate project.
- Fix an error when a Terragrunt module reads a config with `read_terragrunt_config()` that uses the outputs of a `dependency` block.
- Fix Terramate reading `terragrunt.hcl.json` instead of `terragrunt.hcl` in a directory with both, depending on the file system.
- Fix Terragrunt change detection being off when the stacks only have `terragrunt.hcl.json` files.
- Fix Terramate taking a repository without a remote as one with a remote when the git config has a key that contains `remote.`, e.g. `includeIf "hasconfig:remote.*.url:..."`.
  Commands then failed with `unable to reach remote default branch`.
- Fix change detection missing a changed local Terraform module when two modules call different modules with the same relative source, e.g. `../common`.
- Fix change detection parsing a local Terraform module again for every stack that uses it. Each module is now checked once per command.
- Fix `debug show metadata`, `debug show globals`, `debug show runtime-env`, `debug show generate-origins`, `script info` and `trigger` hanging forever with `--changed` in a project with Terragrunt stacks.
  They now select the stacks that `list --changed` selects.
- Fix `terramate.config.change_detection.terragrunt.enabled = "off"` not turning off Terragrunt completely.
  The dependency flags of `list`, `run` and `script run`, e.g. `--include-all-dependencies`, still followed Terragrunt `dependency` blocks,
  and `--changed` and the dependency flags still read the Terragrunt configurations and reported their errors and warnings.
- Fix change detection failing on the Terragrunt module of a stack whose changes are ignored with `terramate trigger --ignore-change`.
  Such a stack is now skipped before its module is read.
- Fix the run order of the selected stacks ignoring `before`, `after` and nested stacks when the order goes through a stack that is not selected.
  E.g. `list --changed --run-order` could print a nested stack before its parent stack, and a stack that is not selected with `after = ["/a"]` and `before = ["/b"]` did not run `a` before `b`.
  For the same stacks, `list --run-order` now prints the order in which `run` without `--parallel` runs them.
  A cycle of `before` and `after` among stacks that are not selected now fails the command if it is connected to a selected stack, as it already did when all stacks were selected.
- Fix `run --changed` and `script run --changed` failing on an invalid `stack` block, e.g. a `watch` entry that is a directory, when no stack changed.
- Fix `experimental run-graph` drawing no edges from parent stacks to their nested stacks, and drawing stacks with the same name as one node.
  It now draws the graph by which `list --run-order` and `run` order the stacks: one edge per stack named in `before` or `after`, and one edge from the nearest parent stack to each nested stack.
  It also draws the stacks that connect to the stacks of the working directory through `before` and `after` in either direction.
- Fix `experimental run-graph` taking time that doubles with each stack that has two paths to the same stack, so that a graph of a few dozen stacks never finished.

## 0.17.4

### Fixed

- Fix non-deterministic ordering of attributes in `terramate ui`.
- Fix chance of skipped components in nested bundle stacks on first run of `terramate generate`.
- Fix multiselect inputs with `prompt.options` not accepting an empty selection in `terramate ui`.

## 0.17.3

### Added

- Add support for collections of bundle references, e.g. `type = list(bundle(<class>))`.
  In `terramate ui` such an input is a multi-select over the bundles of that class.

### Fixed

- Fix `terramate ui` crash when using specific input types that are not supported by a form.
- Fix inputs without a `prompt` block being dropped from the config when a bundle instance is reconfigured or promoted in `terramate ui`.
- Fix multiselect list changes being applied to the input form before confirmation in `terramate ui`.

## 0.17.2

### Fixed

- Fix misleading error message when a remote bundle/component source is not found.
- Fix missing scrolling in `terramate ui` scaffold environment selection.
- Fix bundle lookup when the same alias is used for bundles of different classes.
- Fix input values being dropped when editing deeply nested objects with multiple attributes.

## 0.17.1

### Added

- Hide bundles in the `terrmate ui` promote list, if they reference other bundles that would not exist in the target environment.
  - This prevents errors that would otherwise occur once the bundle has been promoted.
- Add support for `lets` block in bundles. Outside the `lets` block, expressions can be referenced as `bundle.let.<name>`.
  - The block is evaluated after bundle inputs, but before exports and bundle stacks.

## 0.17.0

### Added

- Add support `type = bundle(<class>)` to inputs and attributes. Usage example:
  ```hcl
  input "parent_team" {
    type        = bundle("terramate.io/tf-github-team")
    prompt      = "Parent Team"
    options = tm_concat(
      [{ name = "-- None --", value = null }],
      [for parent in tm_bundles("terramate.io/tf-github-team") : parent.alias]
    )
    default = null
  }
  ```
- Add new command `terramate ui`. This is the successor to `terramate scaffold` with many improvements and new features:
  - Workflows for Reconfigure and environment Promote with diff viewer.
  - Staging area to apply multiple changes during the same session.
  - Custom input forms for all types of the new type system.
    - Nested forms for objects, including input forms for attributes.
    - Nested bundle creation.
  - New `input.prompt{...}` block to deprecate `input.prompt = ...` etc. Example:
    ```
    input "multiline_input" {
      type        = string
      description = "Description"

      prompt {
        text = "Required Multiline input"
        multiline = true
      }
    }
    ```
    This is supported for inputs and attributes.
- Add `terramate.stack.parent.tags` metadata to stacks that are part of a parent-child hierarchy.

### Changed

- Local bundles and component definitions are no longer limited to the `/bundles` and `/components` root, but can be anywhere in the project.

### Fixed

- Fix non-deterministic order of `tm_bundles` results.

## 0.16.0

### Merged from Terramate Catalyst

- Add new bundles and components framework.
  - Latest feature: First-class support for environments, see http://terramate.io/docs/environments for details.
- Update `generate` to implement bundle/component code generation.
- Add new `scaffold` command that provides an interactive UI to instantiate bundles.
- Add new `component create` command to auto-create component defintions from existing Terraform modules.

### Added

- Add orchestration metadata fields to `terramate debug show metadata` command output.
  - The command now displays `before`, `after`, `wants`, and `wanted_by` fields for each stack.

### Fixed

- Fix `terramate list --changed --why` flag not working.

## 0.15.5

### Fixed

- Improve Bitbucket PR fetching logic.
  - Use `BITBUCKET_PR_ID` when provided, instead of searching for the PR through API queries.
  - Fix PR detection for merged PRs in deployment runs.
  - Implement missing pagination in API queries.
- Fix error in safeguards when the name of the Git default branch matches multiple remote branch names.
- Fix auto-detection of `--git-change-base` for running change detection with disabled safeguards on commits that are behind main.
  - Before, this would compare changes to the latest commit on the main branch.
  - Now, it uses the result of `git merge-base` between the current commit and the latest commit on the main branch.

## 0.15.4

### Added

- Add support for the `.tofu` file extension in places where `.tf` files are considered. This includes:
  - `create --all-terraform` to detect stacks.
  - Any commands that support change detection (`--changed`).
  - Files downloaded by `tm_vendor`.

## 0.15.3

### Fixed

- Fix reporting false errors during Terragrunt module loading under rare conditions.

## 0.15.2

### Fixed

- Fix invalid API query in Bitbucket integration.

## 0.15.1

### Added

- Add support for multi-project workspaces to Terramate language server.

### Fixed

- Fix `tm_slug(null)` expressions turning their containing HCL collection types to `null` during code generation.

## 0.15.0

### Changed

- Change the protocol with Terramate Cloud to send drift check runs to start and end instead of a single fire and forget operation.
- (**BREAKING CHANGE**) Upgraded Terragrunt dependency from v0.55.21 to v0.82.0. This major version jump may introduce breaking changes in Terragrunt integration, particularly around configuration parsing and hook execution behavior.
- Deprecated `--include-output-dependencies` and `--only-output-dependencies` flags in favor of the new, more comprehensive dependency management flags

### Added

- Send command logs (stdout and stderr) to Terramate Cloud when
  `--sync-drift-status` is set in `terramate run` and `terramate script run` commands.
- Allow tags to start with numbers.
- Add new CLI flags for dependency management in `list`, `run`, and `script run` commands:
  - `--include-all-dependencies`: Add all stacks that the selected stacks depend on (direct + transitive) to the selection
  - `--include-direct-dependencies`: Add stacks that the selected stacks directly depend on to the selection
  - `--include-all-dependents`: Add all stacks that depend on the selected stacks (direct + transitive) to the selection
  - `--include-direct-dependents`: Add stacks that directly depend on the selected stacks to the selection
  - `--only-all-dependencies`: Replace selection with only all stacks that the selected stacks depend on (direct + transitive)
  - `--only-direct-dependencies`: Replace selection with only stacks that the selected stacks directly depend on
  - `--only-all-dependents`: Replace selection with only stacks that depend on the selected stacks (direct + transitive)
  - `--only-direct-dependents`: Replace selection with only stacks that directly depend on the selected stacks
  - `--exclude-all-dependencies`: Remove all stacks that the selected stacks depend on from the selection
  - `--exclude-all-dependents`: Remove all dependent stacks from the selection
  - Support for both Terragrunt and Terramate dependencies in the new dependency flags
- Add go-to definitions and symbol renaming capabilities to the language server for `globals`, `let` and `terramate.run.env.*` statements
- Add `--full` flag to `terramate version` to include the full product name in the version output.

### Fixed

- Fix invalid Terragrunt argument errors on Terraform hooks that use conditional "if" logic. The upgrade to Terragrunt v0.82.0 resolves issues with hook execution behavior.

## 0.14.7

### Added

- Add support for most recent Terragrunt versions. Terramate will now detect the installed Terragrunt version and set internal commandline flags accordingly.

### Fixed

- Apply `--include-output-dependencies` and `--only-output-dependencies` flags when used together with `--no-recursive`.
- Change the output buffering behaviour of `run` and `script run` to allow the use of interactive prompts
  (e.g. `terraform apply`) that wait for input in the same line.
  - Fix a regression for this specific use-case, which was introduced in `0.14.4`, where all output was buffered by line.
  - Only supported when running (1) not in parallel and (2) not syncing to Terramate Cloud.
    Otherwise, the output will be buffered by line to avoid issues.
- Fix handling of `null` values for `tm_slug()`. They will now be passed through, so `tm_slug(null)` -> `null`.

## v0.14.6

### Added

- Add more filters flags for `trigger` and `debug show {metadata,globals,generate-origins,runtime-env}` commands.
  Some flags were listed in the help, but ignored by the command. The following flags work as intended now:
  - `--status`
  - `--drift-status`
  - `--deployment-status`
  - `--tags`
  - `--no-tags`

## v0.14.5

### Added

- Add `tm_unslug()` function: New stdlib function that maps slugs back to their original human-readable strings using a provided dictionary. Supports both `string` and `list(string)` inputs, with the output shape mirroring the input. Features include:

  - Dictionary-based reverse mapping for reliable unslugging
  - Normalization of input slugs (lowercase, collapsed separators, trailing separator removal)
  - Collision detection with typed error (`UnslugErrorIndeterministic`)
  - Round-trip guarantee: `tm_unslug(tm_slug(word), dictionary) == word` for all words in dictionary
  - Extensive special character support (Unicode, emoji, punctuation, etc.)

- Add `tm_slug()` function: New stdlib function that converts strings to URL-safe slugs. Accepts both `string` and `list(string)` inputs, returning the appropriately typed slugified result. Properly handles null values in list or tuple elements without panics.

  ```hcl
  tm_slug("Hello World!")
  # Returns: "hello-world"

  tm_slug(["Feature/Branch", "Bug Fix", "Release 2.0"])
  # Returns: ["feature-branch", "bug-fix", "release-2-0"]
  ```

- Add `tm_joinlist()` function for joining nested lists of strings with a separator.

  ```hcl
  tm_joinlist("/", [["root"], ["root", "child"], ["root", "child", "leaf"]])
  # Returns: ["root", "root/child", "root/child/leaf"]
  ```

- Add `tm_tree()` function for constructing hierarchical paths from parent-child relationships.

```hcl
  tm_tree([[null, "root"], ["root", "child1"], ["root", "child2"], ["child1", "leaf"]])
  # Returns: [["root"], ["root", "child1"], ["root", "child1", "leaf"], ["root", "child2"]]
```

- Add support for slashes (`/`) in tags.

## v0.14.4

### Fixed

- Fix ANSI escape codes that are printed to the console when running terragrunt commands with the `--parallel` flag.

## v0.14.3

### Added

- Add option `--plan-render-timeout` to `run`, and the corresponding script command option `plan_render_timeout`.
  - This configures the maximum time to wait (in seconds) for rendering change summaries from plan files, which will be sent to Terramate Cloud.
  - The previous default value was hardcoded at 300 seconds. In most scenarios this is more than enough,
    but there have been reported cases where rendering the changes took longer.
  - Exceeding the timeout will skip sending the change summaries, but the command status and logs are still sent.

## v0.14.2

### Fixed

- Fix crash in the `terramate cloud login --sso` command.

## v0.14.1

### Fixed

- Fix crash in the `terramate install-completions` command.
- Fix error on duplicate Terragrunt dependencies in `create --all-terragrunt`.
  - Duplicates are now removed and the command will no longer fail.
- Fix mistakenly detecting stacks as changed on changes in referenced Terraform modules.
  - A change in a module that is referenced by `stack-a` would also mark `stack-aa` as changed (and other stacks with a common name prefix).

## v0.14.0

### Fixed

- **BREAKING CHANGE** Massively improve stack order evaluation performance.

  This affects and improves commands that use the stack order, i.e. `run`, `run script`, `list --run-order`.
  As a consequence, the evaluation order of _unrelated_ stacks may change.

  - Example 1:
    Nested stacks `a` must be executed after their parent stacks, but `/stack1` and `/stack2` are independent.

    Old run order:

    ```
    /stack1
    /stack1/a
    /stack2
    /stack2/a
    ```

    New run order:

    ```
    /stack1
    /stack2
    /stack1/a
    /stack2/a
    ```

  - Example 2:
    `stack2` must be executed after `stack1`, but `stack1` and `stack3` are independent in the follwing configuration:

    ```
    /stack1
    /stack2 (after=[stack1])
    /stack3
    ```

    Old run order:

    ```
    /stack1
    /stack2
    /stack3
    ```

    New run order:

    ```
    /stack1
    /stack3
    /stack2
    ```

  The new rule recursively aligns stacks that are independent into groups.

  - The first group contains all initially independent stacks.
  - The second group contains all stacks that just depended on stacks in the first group.
  - The third group contains all stacks that just depended on stacks in both previous groups.
  - The fourth group and following groups continue in the same way.

  Stacks in each group are ordered lexicographically and returned as the order of execution when running sequentially.

  The run order when using the `--parallel` flag is not affected by this change.

## v0.13.3

### Added

- Support `tag:<query>` selectors in stack attributes `wants` and `wanted_by`.
- Add support for creating previews and detecting merge request metadata in Gitlab merged results pipelines.

## v0.13.2

### Fixed

- Upgrade dependency `github.com/cli/go-gh/v2` from `v2.11.1` to `v2.12.1`.
  - Previous version had vulnerabilities that did not affect `terramate`, but would show up in security reports.

## v0.13.1

### Added

- Parallel loading of Terragrunt modules.

### Fixed

- Fix Terragrunt integration not skipping hidden directories and not honoring `.tmskip` file.

## v0.13.0

### Added

- Add support for Single-Sign-On login.
  - Use `terramate cloud login --sso` for SSO enabled organizations.

### Changed

- (**BREAKING CHANGE**) Make `terramate.cloud.organization` or `TM_CLOUD_ORGANIZATION` environment variable required when using the cloud features.

## v0.12.1

### Fixed

- Fix `terramate cloud login --github` when the Github email is not verified but the associated Firebase account is verified.

## v0.12.0

### Added

- Synchronize additional metadata about PR collaborators (reviewers, assignees, etc.) to Terramate Cloud so that actionable items can be shown to the linked users.
- Add `terramate.config.cloud.location` attribute to set the Terramate Cloud region to use.
  - If you set `terramate.config.cloud.location = "us"` then [https://us.cloud.terramate.io](https://us.cloud.terramate.io) URL is used for all cloud features.
  - If not set, the default is `eu`.

### Fixed

- Fix Terragrunt stdout/stderr log in Terramate Cloud.
  - Terragrunt changed the output format in newer versions, which causes issues with output formatting in Terramate Cloud.
    To keep the old output format, we export the following variables when running `terramate run --terragrunt -- cmd`.
    - `TERRAGRUNT_FORWARD_TF_STDOUT=true`
    - `TERRAGRUNT_LOG_FORMAT=bare`
- Fix Terramate Cloud plan creation command not using environ defined in `terramate.config.run.env`.
  - This can lead to a version mismatch between the user-supplied run command and the one used for creating the plan details.
- Fix misleading error message in the case that Terramate Cloud onboarding is incomplete.

## v0.11.9

### Changed

- Promote `terramate experimental trigger` to `terramate trigger`.
  - Invalid trigger files will now be detected as an error instead of being skipped.
    This should not change behaviour in any expected use cases, so it is not a breaking change.

## v0.11.8

### Added

- Add `terramate [run, script run] --{include,only}-output-dependencies` flags.
  - These flags are needed for initializing the output dependencies of stacks which had its dependencies not changed in the same run.
  - The `--include-output-dependencies` flag includes the output dependencies in the execution order.
  - The `--only-output-dependencies` flag only includes the output dependencies in the execution order.

### Fixed

- Fix the sync of `base_branch` information in the Terramate Cloud deployment.

## v0.11.7

### Added

- Add `--no-generate` to `terramate experimental clone` to skip the generation phase after the clone.

### Fixed

- Fix an edge case crash in `terramate list` when using the `--status` flag.

## v0.11.6

### Fixed

- Fix race condition when using `parallel` in combination with `outputs-sharing`.

## v0.11.5

### Added

- Add support for Terramate Cloud API keys for machine-to-machine communication.
  - You can connect to Terramate Cloud using API keys exported as `TMC_TOKEN` environment variable.
  - The API Key configuration has precedence over all other authentication methods.
- Add support for unprefixed Bitbucket URLs in Terraform `module.source`.
- Add support for Bitbucket Cloud Pipelines in the Terramate Cloud features.

### Fixed

- Fix `terramate list --changed` panic when a Terraform module references a path outside the project root.

## v0.11.4

### Added

- Add support for tracking `file()` usages in Terragrunt files for enhancing the change detection.
  - Now if you have Terragrunt modules that directly read files from elsewhere in the project, Terramate will
    mark the stack changed whenever the aforementioned file changes.
- Add telemetry to collect anonymous usage metrics.
  - This helps us to improve user experience by measuring which Terramate features are used most actively.
    For further details, see [documentation](https://terramate.io/docs/cli/telemetry).
  - Can be turned off by setting `terramate.config.telemetry.enabled = false` in the project configuration,
    or by setting `disable_telemetry = true` in the user configuration.
- Add `create --all-terragrunt --tags a,b,c` for creating all discovered Terragrunt stacks with the given tags.
- Add `create --all-terraform --tags a,b,c` for creating all discovered Terraform stacks with the given tags.

### Fixed

- Fix the command-line parsing of `run` and `script run` which were not failing from unknown flags.
- Fix `create --all-terragrunt` creating Terragrunt stacks with cycles.
- Improve the error reporting of the Outputs Sharing feature.
- Fix crash in the Terragrunt integration when the project had modules with dependency paths outside the current Terramate project.
  - A warning will be shown for such configurations.
- Fix the Terragrunt scanner not supporting nested modules.

## v0.11.3

### Fixed

- Fix Terragrunt modules change detection.

## v0.11.2

### Added

- Add `terramate.stack.parent.id` metadata to stacks that are part of a parent-child hierarchy.

### Fixed

- Nested `map` blocks not rendered if the `value` block contain no attributes.
- Fix `terramate fmt` not respecting the `.tmskip` file.
- Fix the `terramate fmt` not recursively formatting `.tmgen` files.

## v0.11.1

### Added

- Faster code generation through parallelization.
  - Enabled by default, use `terramate generate --parallel <n>` to control the amount of concurrent units (default = number of logical CPU cores).

## v0.11.0

### Added

- Add `--enable-change-detection=<options>` and `--disable-change-detection=<options>` to the commands: `terramate list`, `terramate run` and `terramate script run`.
  - These flags overrides both the default change detection strategy and the configuration in `terramate.config.change_detection.git` block.
- Add support for using `TM_ARG_*` environment variables to configure cli commands.
  Note: This is an incremental change. Only global flags and `terramate run` flags were added for now.
  - For example: Use `TM_ARG_CHDIR=stacks/prod TM_ARG_RUN_REVERSE=1 terramate run -- terraform apply` to run from inside `stacks/prod` and with reversed execution order (which is the same as `terramate --chdir stacks/prod run --reverse -- terraform apply`).

### Changed

- **(Breaking change)** The `terramate list --changed` now considers _untracked_ and _ uncommitted_ files for detecting changed stacks.
  - This behavior can be turned off by `terramate.config.change_detection.git.untracked = "off"` and `terramate.config.change_detection.git.uncommitted = "off"`.
- **(Breaking change)** Remove the deprecated `terramate experimental run-order`.
  - The `terramate list --run-order` was introduced in version `v0.4.5` and provides the same functionality as the removed command.

## v0.10.9

### Added

- Add support for dot (`.`) in the tag syntax.
  - Now you can add tags like `v1.0.0-abc_xyz`

### Changed

- The **Outputs Sharing** feature now has no default value for the `sensitive` field of `input` and `output` blocks.

## v0.10.8

### Fixed

- Fix `trigger --ignore-change` not ignoring stacks changed due to Terraform or Terragrunt changes.
- Fix **Outputs Sharing** feature not generating the `output.sensitive` attribute.
- Fix **Outputs Sharing** feature not generating the `variable.sensitive` attribute.

## v0.10.7

### Added

- Add `terramate create --wants ... --wanted-by ...` flags for configuring the `stack.wants` and `stack.wanted_by` attributes, respectively.

### Fixed

- Fix the cleaning up of orphaned files in the `terramate generate` to respect the `-C <dir>` flag.
- Fix the value of `terramate.stack.path.basename` and `terramate.root.path.basename` which were given the value of `"\\"` in the case the stack was defined at the project root directory.

### Changed

- Several performance improvements in the change detection.

## v0.10.6

### Fixed

- Fix "outdated-code" safeguard giving false positive results for files generated
  in subdirectory of stacks.

## v0.10.5

### Fixed

- Fix `outputs-sharing` experiment to use `type = any` for generated Terraform input variables in dependent stacks.
- Fix `outdated-code` safeguard not working for `generate_file` blocks with `context=root` option.

## v0.10.4

### Added

- Add `tm_hclencode()` and `tm_hcldecode()` functions for encoding and decoding HCL content.

### Fixed

- Fix `go install` by removing a not needed `replace` directive in the `go.mod`.
- Fix `git` URI normalization in case the project path component begins with a number.

## v0.10.3

### Changed

- Use OpenTofu functions instead of Terraform `v0.15.3` functions.

### Added

- Add `tm_strcontains(string, substr)`.
- Add `tm_startswith(string, prefix)`.
- Add `tm_endswith(string, suffix)`.
- Add `tm_timecmp(t1, t2)`.
- Add `tm_cidrcontains(cidr, ip)`
- Add experimental support for `tm_tomlencode` and `tm_tomldecode`.
  - Can be enabled with `terramate.config.experiments = ["toml-functions"]`.

## v0.10.2

### Fixed

- Fix `outputs-sharing` failure cases not synchronizing to Terramate Cloud.

## v0.10.1

### Added

- Add `sharing_backend`, `input` and `output` blocks for the sharing of stack outputs as inputs to other stacks.
  - The feature is part of the `outputs-sharing` experiment and can be enabled by setting `terramate.config.experiments = ["outputs-sharing"]`.

### Fixed

- Fix the repository normalization for Gitlab subgroups.
  - Now it supports repository URLs like `https://gitlab.com/my-company-name/my-group-name/my-other-group/repo-name`.
- Fix a deadlock in the `terramate run` and `terramate script run` parallelism by
  releasing the resources in case of errors or if dry-run mode is enabled.

## v0.10.0

### Added

- Add support for generating files relative to working directory. Both examples below only generate files inside `some/dir`:
  - `terramate -C some/dir generate`
  - `cd some/dir && terramate generate`

## v0.9.5

### Fixed

- Fix the repository normalization for Gitlab subgroups.
  - Now it supports repository URLs like `https://gitlab.com/my-company-name/my-group-name/my-other-group/repo-name`.
- Fix a deadlock in the `terramate run` and `terramate script run` parallelism by
  releasing the resources in case of errors or if dry-run mode is enabled.

## v0.9.4

### Changed

- Use [terramate-io/tfjson](https://github.com/terramate-io/tfjson) in replacement of [hashicorp/terraform-json](https://github.com/hashicorp/terraform-json) for the JSON representation of the plan file.

## v0.9.3

### Fixed

- Fix a missing check for `GITLAB_CI` environment variable.
  - The previews feature can only be used in _Github Actions_ and _Gitlab CI/CD_ and a check for the latter was missing.
- Fix the synchronization of the GitLab Merge Request commit SHA and pushed_at.

## v0.9.2

### Changed

- Reverted: feat: generate files in working directory. (#1756)
  - This change was reverted due to an unaccounted breaking change.

## v0.9.1

### Added

- Add cloud filters `--deployment-status=<status>` and `--drift-status` to commands below:
  - `terramate list`
  - `terramate run`
  - `terramate experimental trigger`
- Add support for generating files relative to working directory. Both examples below only generate files inside `some/dir`:
  - `terramate -C some/dir generate`
  - `cd some/dir && terramate generate`
- Add synchronization of Gitlab Merge Request and CI/CD Metadata.

### Fixed

- Fix crash when supplying a tag list with a trailing comma separator.

## v0.9.0

### Added

- Add support for `[for ...]` and `{for ...}` expressions containing Terramate variables and functions inside the `generate_hcl.content` block.
- Add experimental support for deployment targets. This allows to keep separate stack information when the same stacks are deployed to multiple environments, i.e. production and staging.
  - Can be enabled with `terramate.config.experiments = ["targets"]` and `terramate.config.cloud.targets.enabled = true`.
  - Once enabled, commands that synchronize or read stack information to Terramate Cloud require a `--target <target_id>` parameter. These include:
    - `terramate run --sync-deployment/--sync-drift-status/--sync-preview`
    - `terramate script run`
    - `terramate run --status`
    - `terramate list --status`
    - `terramate cloud drift show`
- Add `script.lets` block for declaring variables that are local to the script.
- Add `--ignore-change` flag to `terramate experimental trigger`, which makes the change detection ignore the given stacks.
  - It inverts the default trigger behavior.
- Add `--recursive` flag to `terramate experimental trigger` for triggering all child stacks of given path.

### Fixed

- Fix `terramate experimental trigger --status` to respect the `-C <dir>` flag.
  - Now using `-C <dir>` (or `--chdir <dir>`) only triggers stacks inside the provided dir.
- Fix the update of stack status to respect the configured parallelism option and only set stack status to be `running` before the command starts.
- Fix `terramate experimental trigger` gives a misleading error message when a stack is not found.

### Changed

- (**BREAKING CHANGE**) The format of the generated code may change while being still semantically the same as before. This change is marked as "breaking", because this may trigger change detection on files where the formatting changes.

## v0.8.4

### Fixed

- Fix limitation preventing `tm_dynamic.attributes` use with map types.
- Fix the loading of `terramate.config.run.env` environment variables not considering equal signs in the value.

## v0.8.3

### Fixed

- Fix potential crash when trying to obtain the pull request metadata associated with a Github repository.

## v0.8.2

### Added

- Add support for Gitlab `id_token` OIDC.
  - You can connect to Terramate Cloud using [Gitlab id_token](https://docs.gitlab.com/ee/ci/secrets/id_token_authentication.html) exported as a `TM_GITLAB_ID_TOKEN` environment variable.

### Fixed

- Fix issue with handling paginated responses from Github API when retrieving review and GHA action metadata.

## v0.8.1

### Fixed

- Fix incorrect warning emitted by the parser in the case `terramate.config.run.env` is defined outside project root.

## v0.8.0

### Added

- Add support for hierarchical configuration of the stack run-time environment variables.
  - The `terramate.config.run.env` declared closer to the stack has precedence over
    declarations in parent directories.
- Full support for OpenTofu plan files when synchronizing deployments, drifts or previews to Terramate Cloud:
  - Add CLI option `--tofu-plan-file=FILE`
  - Add Terramate Scripts command option `tofu_plan_file = FILE`

### Changed

- (**BREAKING CHANGE**) Use `terramate.required_version` to detect project root if git is absent.
  - This is only a breaking change for projects not using `git`.

## (v0.7.0)

### Tested

- Issue a test-only release that includes everything that was published in v0.6.5

## v0.6.7

### Fixed

- Fix potential crash when trying to obtain the pull request metadata associated with a Github repository.

## v0.6.6

### Fixed

- Fix issue with handling paginated responses from Github API when retrieving review and GHA action metadata.

## v0.6.5

### Added

- Add `terramate.config.change_detection.terragrunt.enabled` attribute. It supports the values below:
  - `auto` (_default_): Automatically detects if Terragrunt is being used and enables change detection if needed.
  - `force`: Enables Terragrunt change detection even if no Terragrunt file is detected in any stack.
  - `off`: Disables Terragrunt change detection.

### Fixed

- Fix a performance regression in repositories having a lot of stacks.

## v0.6.4

### Fixed

- Fix `terramate fmt --detailed-exit-code` not saving the modified files.

## v0.6.3

### Fixed

- Fix the `generate_*.inherit=false` case when the blocks are imported and inherited in child stacks.

## v0.6.2

### Fixed

- Fix remaining naming inconsistencies of some `cloud` script options.
  - Rename CLI option `--sync-layer` to `--layer`
  - Rename CLI option `--sync-terraform-plan-file` to `--terraform-plan-file`
  - Rename Terramate Script option `sync_layer` to `layer`
  - Rename Terramate Script option `sync_terraform_plan_file` to `terraform_plan_file`
  - Old flags and command options are still supported as aliases for the new ones.

## v0.6.1

### Experiments

- Promote Terragrunt integration experiment to stable.
  - Please remove `terragrunt` from `terramate.config.experimental` config.
- Add new experiment `tmgen` which allows to generate HCL files in stacks without `generate_hcl` configurations.
  - Please enable the experiment with `terramate.config.experimental = ["tmgen"]`.

### Added

- Add `generate_*.inherit` attribute for controlling if generate blocks must be inherited
  into child stacks.
- Add `terramate cloud login --github` for authenticating with the GitHub account.
- Add `terramate create --watch` flag for populating the `stack.watch` field at stack creation.
- Add support for parsing and generating code containing HCL namespaced functions.
  - Check [HCL Changes](https://github.com/hashicorp/hcl/pull/639) for details.

### Changed

- Rename Terramate Cloud options
  - Rename CLI option `--cloud-sync-deployment` to `--sync-deployment`
  - Rename CLI option `--cloud-sync-drift-status` to `--sync-drift-status`
  - Rename CLI option `--cloud-sync-preview` to `--sync-preview`
  - Rename CLI option `--cloud-sync-layer` to `--sync-layer` (WARN: fixed in next release to `--layer`)
  - Rename CLI option `--cloud-sync-terraform-plan-file` to `--sync-terraform-plan-file` (WARN: fixed in next release to `--terraform-plan-file`)
  - Rename CLI option `--cloud-status` to `--status`
  - Rename Terramate Script option `cloud_sync_deployment` to `sync_deployment`
  - Rename Terramate Script option `cloud_sync_drift-status` to `sync_drift_status`
  - Rename Terramate Script option `cloud_sync_preview` to `sync_preview`
  - Rename Terramate Script option `cloud_sync_layer` to `sync_layer` (WARN: fixed in next release to `layer`)
  - Rename Terramate Script option `cloud_sync_terraform_plan_file` to `sync_terraform_plan_file` (WARN: fixed in next release to `terraform_plan_file`)
  - Rename Terramate Script option `cloud_status` to `status`
  - Old flags and command options are still supported as aliases for the new ones.

### Fixed

- Fix a panic in the language server when editing a file outside a repository.

## v0.6.0

### Added

- (**BREAKING CHANGE**) Enable change detection for dotfiles. You can still use `.gitignore` to ignore them (if needed).
- Add a new flag `--continue-on-error` to `terramate script run`. When the flag
  is set and a command in a script returns an error:
  - The script execution will be aborted and no further commands or jobs from that script will be run on the current stack node.
  - The script execution will continue to run on the next stack node.
  - `terramate script run` will return exit code 1 (same behavior as `terramate run --continue-on-error`).
- Add a new flag `--reverse` to `terramate script run`. When the flag is set, the script execution will happen in the reverse order of the selected stacks. This is similar to `terramate run --reverse`.
- Improve Terragrunt Integration for Terramate Cloud by adding `--terragrunt` flag and `terragrunt` script option to use `terragrunt` binary to create change details when synchronizing to Terramate Cloud

### Fixed

- Fix a bug in the dotfiles handling in the code generation. Now it's possible to generate files such as `.tflint.hcl`.
- Fix the cloning of stacks containing `import` blocks.

### Changed

- (**BREAKING CHANGE**) Removes the option `terramate.config.git.default_branch_base_ref`.
- (**BREAKING CHANGE**) The code generation of HCL and plain files was disallowed inside dot directories.

## v0.5.5

### Added

- Add `script.job.name` and `script.job.description` attributes.

## v0.5.4

### Fixed

- Fix `--cloud-status` flag when stacks were synchronized with uppercase in the `stack.id`.
- Fix `terramate cloud drift show` when used in stacks containing uppercase in the `stack.id`.
- Fix `cloud_sync_terraform_plan_file` option for previews in scripts

## v0.5.3

### Fixed

- Fix an issue that prevented stack previews from being created when using uppercase letters in stack IDs.

## v0.5.2

### Fixed

- Fix an inconsistency in `stack.id` case-sensitivity when `--cloud-sync-*` flags are used.

## v0.5.1

### Added

- Add Terragrunt change detection.
  - Terramate understands the structure of `terragrunt.hcl` files and detects changes if any other Terragrunt referenced file changes (`dependency`, `dependencies` and `include` blocks, function calls like `find_in_parent_folders()`, `read_terragrunt_config()`).
- Add `before` and `after` configuration to Terragrunt stacks created by `terramate create --all-terragrunt`.

## v0.5.0

### BREAKING CHANGES

> [!IMPORTANT]
> When using nested stacks and tags in `before` and `after` the order of execution was wrong.
> This is now fixed but but can lead to a change in the order of execution in some rare cases.
> Please check the `terramate list --run-order` after upgrading to ensure you run stacks in the correct order.

### Added

- Add `terramate.config.generate.hcl_magic_header_comment_style` option to change the comment style for magic headers to `#` instead of `//`
- Add support for formatting single files or stdin with `terramate fmt`
- Add support for `--cloud-status` filter to `terramate run`
- Add support for `--cloud-status` filter to `terramate script run`
- Add support to synchronize previews to Terramate Cloud via new `terramate run --cloud-sync-preview`
- Add `script.name` attribute.
  - The commands `terramate script info`, `terramate script list` and `terramate script tree` were updated to show the script name (when available).
- Improve user experience when using Terramate with existing Terragrunt projects.
  - Add `terramate create --all-terragrunt` option, which will automatically create Terramate stacks for each Terraform module.
- Allow to run independent stacks in parallel for faster deployments and better utilization of system resources in general.
  - Add `--parallel=N` (short `-j N`) option to `terramate run` and `terramate script run` to allow running up to `N` stacks in parallel.
  - Ordering constraints between stacks are still respected, i.e. `before`/`after`, parent before sub-folders.
- Add `cloud_sync_drift_status` option to `script` block commands. It allows for synchronizing the
  stack drift details from script jobs.
- Add --cloud-sync-layer to allow users to specify a preview layer, e.g.: `stg`, `prod` etc.
  - This is useful when users want to preview changes in a specific terraform workspace.
- Add `--cloud-sync-layer` and `--cloud-sync-preview` to `script` block, this would allow users to synchronize previews to Terramate Cloud via script jobs.

### Fixed

- Fix a panic in language server with a project containing errors on root directory
- Fix the execution order when using `tag` filter in `after/before` in conjunction with implicit order for nested stacks. (BREAKING CHANGE)
- Fix escape sequences being interpreted in heredocs (issue #1449)

## v0.4.8

### Fixed

- Fixed inconsistency in `stack.id` case-sensitivity when `--cloud-sync-*` flags are used.

### Changed

- Reverted change in the previous release because the fix didn't address all cases.

## v0.4.7

### Fixed

- Remove lowercase validation from `stack.meta_id` (`stack.id` in the stack block)
  - This would allow users to sync stacks to Terramate Cloud with upper case characters in the `stack.id` attribute.

## v0.4.6

### Fixed

- Use `repository` filter when listing Terramate Cloud stacks.
  - It makes the `--cloud-status=<status>` flag faster and potentially less brittle for cases where other repositories have issues.

## 0.4.5

### Added

- Add support for `stack_filter` blocks in `generate_file` blocks
- Add `list --run-order` flag to list stacks in the order of execution
- Add support for `terramate` in linting, pre-commit and test environments
  - Add `--detailed-exit-code` to `terramate fmt` and `terramate generate` commands:
    - An exit code of `0` represents successful execution and no changes made
    - An exit code of `1` represents the error state, something went wrong
    - An exit code of `2` represents successful execution but changes were made

### Changed

- Refactor Safeguards

  - Add `disable_safeguards` configuration and `--disable-safeguards` CLI option with possible values
    - `all` Disable ALL safeguards (use with care)
    - `none` Enable ALL safeguards
    - `git` Disable all git related safeguards:
      - `git-untracked` Disable Safeguard that checks for untracked files
      - `git-uncommitted` Disable Safeguard that checks for uncomitted files
      - `git-out-of-sync` Disable Safeguard that checks for being in sync with remote git
    - `outdated-code` Disable Safeguard that checks for outdated code

- Promote cloud commands from `experimental`

  - `terramate cloud login`
  - `terramate cloud info`
  - `terramate cloud drift show`

- Improve support for synchronization of deployments to Terramate Cloud

  - Add `cloud_sync_deployment` flag to Terramate Scripts Commands
  - Add `cloud_sync_terraform_plan_file` flag to Terramate Scripts Commands when synchronizing deployments.
  - Add `--cloud-sync-terraform-plan-file` support to `terramate run` when synchronizing deployments.

- Promote `--experimental-status` flag to `--cloud-status` flag in
  - `terramate experimental trigger`
  - `terramate list`

### Fixed

- Fix a performance issue in `tm_dynamic.attributes` configuration
- Fix order of execution in `terramate script run`
- Fix a type issue when assigning lists to `script.job.command[s]`

### Deprecated

- Deprecate old safeguard configuration options and issue a warning when used.

## 0.4.4

### Added

- Add `terramate.config.experiments` configuration to enable experimental features
- Add support for statuses `ok`, `failed`, `drifted`, and `healthy` to the `--experimental-status` flag
- Add experimental `script` configuration block

  - Add `terramate script list` to list scripts visible in current directory
  - Add `terramate script tree` to show a tree view of scripts visible in current directory
  - Add `terramate script info <scriptname>` to show details about a script
  - Add `terramate script run <scriptname>` to run a script in all relevant stacks

- Add `stack_filter` block to `generate_hcl` for path-based conditional generation.

- Promote experimental commands

  - `terramate debug show metadata`
  - `terramate debug show globals`
  - `terramate debug show generate-origins`
  - `terramate debug show runtime-env`

- Improve the output of `list`, `run` and `create` commands.

### Fixed

- Fix an issue where `generate_file` blocks with `context=root` were ignored when defined in stacks
- Fix `experimental eval/partial-eval/get-config-value` to not interpret the output as a formatter
- Fix an issue where change detector cannot read global/user git config

## 0.4.3

### Added

- Add `--cloud-sync-terraform-plan-file` flag for synchronizing the plan
  file in rendered ASCII and JSON (sensitive information removed).
- Add configuration attribute `terramate.config.cloud.organization` to select which cloud organization to use when syncing with Terramate Cloud.
- Add sync of logs to _Terramate Cloud_ when using `--cloud-sync-deployment` flag.
- Add `terramate experimental cloud drift show` for retrieving drift details from Terramate Cloud.
- Add support for cloning nested stacks to `terramate experimental clone`. It can also be used to clone directories that
  are not stacks themselves, but contain stacks in sub-directories.

### Changed

- Improve diagnostic messages on various errors

## 0.4.2

### Added

- Add `--cloud-sync-drift-status` flag for syncing the status of drift detection
  to the Terramate Cloud.

### Fixed

- Ensure that SIGINT aborts the execution of subsequent stacks in all cases.
- Remove non-supported functions (`tm_sensitive` and `tm_nonsensitive`)

## 0.4.1

### Added

- Add support for globs in the `import.source` attribute to import multiple files at once.
- Add support for listing `unhealthy` stacks with `terramate list --experimental-status=unhealthy`.
- Add support for triggering `unhealthy` stacks with `terramate experimental  trigger --experimental-status=unhealthy`.
- Add support for evaluating `terramate run` arguments with the `--eval` flag.

### Fixed

- Allow to specify multiple tags separated by a comma when using `terramate create --tags` command.
- Fix inconsistent behavior in `terramate create` vs. `terramate create --all-terraform`, both now populate the name/description fields the same way.

## 0.4.0

### Added

- Introduce the `terramate create --all-terraform` command that can be used to initialize plain terraform projects easily with a Terramate Stack configuration.
  Every directory containing Terraform Files that configure either a `terraform.backend {}` block or a `provider {}` block will be initialized.
- Introduce `terramate create --ensure-stack-ids` to add a UUID as stack ID where `stack.id` is not set. (Promoted from `experimental ensure-stack-id`)

### Changed

- BREAKING CHANGE: Make `stack.id` case insensitive. If you used case to identify different stacks, the stack ID need to be adjusted. If you use the recommended UUIDs nothing has to be done.
- Distribute the Terramate Language Server `terramate-ls` alongside `terramate` to be able to pick up changes faster for IDEs.

## 0.3.1

### Added

- Introduce the `terramate experimental cloud info` command.
- Introduce the `--cloud-sync-deployment` flag (experimental).
- Introduce the `terramate experimental ensure-stack-id` command.

### Fixed

- Fix a crash when `generate_hcl {}` has no `content {}` block defined.

## 0.3.0

### Added

- Add the `terramate experimental cloud login` command.

### Fixed

- Fix a file descriptor leak when loading the configuration tree.
