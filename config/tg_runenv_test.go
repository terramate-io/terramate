// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package config_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/config"
	"github.com/terramate-io/terramate/errors"
	"github.com/terramate-io/terramate/project"
	runenv "github.com/terramate-io/terramate/run"
	"github.com/terramate-io/terramate/test/sandbox"
)

// envSpyCommand is the first argument that makes the test binary act as a
// command that prints the environment variable named by its second
// argument, or its third argument if the variable is not set.
const envSpyCommand = "tg-test-config-env-spy"

func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == envSpyCommand {
		val, ok := os.LookupEnv(os.Args[2])
		if !ok {
			val = os.Args[3]
		}
		fmt.Println(val)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// envSpyCall returns a call of run_cmd that prints the environment variable
// name of the command, or def if it is not set.
func envSpyCall(t *testing.T, name, def string) string {
	t.Helper()
	exe, err := os.Executable()
	assert.NoError(t, err)
	return fmt.Sprintf(`trimspace(run_cmd("--terragrunt-quiet", %q, %q, %q, %q))`,
		filepath.ToSlash(exe), envSpyCommand, name, def)
}

// loadRootInRunEnv loads the configuration of the project at rootdir, with
// the Terragrunt modules in the environment of terramate.config.run.env and
// with the values of --terragrunt-feature, as the engine sets them.
func loadRootInRunEnv(t *testing.T, rootdir string, features ...string) *config.Root {
	t.Helper()
	root, err := config.LoadRoot(rootdir)
	assert.NoError(t, err)
	root.SetTerragruntEnv(config.TerragruntEnv{
		Vars: func(st *config.Stack) (map[string]string, error) {
			env, err := runenv.LoadEnv(root, st)
			if err != nil {
				return nil, err
			}
			vars := map[string]string{}
			for _, kv := range env {
				name, val, _ := strings.Cut(kv, "=")
				vars[name] = val
			}
			return vars, nil
		},
		Features: features,
	})
	return root
}

// terragruntModule returns the Terragrunt module of the stack at dir.
func terragruntModule(t *testing.T, root *config.Root, dir string) (string, error) {
	t.Helper()
	tree, ok := root.Lookup(project.NewPath(dir))
	assert.IsTrue(t, ok, "stack %s not found", dir)
	mod, err := tree.TerragruntModule()
	if err != nil {
		return "", err
	}
	assert.IsTrue(t, mod != nil, "stack %s is not a module", dir)
	return mod.Source, nil
}

func runEnvConfig(vars string) string {
	return `terramate {
  config {
    run {
      env {
        ` + vars + `
      }
    }
  }
}
`
}

// The module of a stack is the one of the environment of the stack: a
// variable of the closest run.env wins over the ones of the parents and of
// Terramate, and a variable that run.env unsets has the value of Terramate.
func TestTerragruntModuleOfTheEnvOfItsStack(t *testing.T) {
	t.Parallel()

	const tgConfig = `terraform {
  source = "github.com/some/repo//${get_env("TM_TEST_TG_REGION", "eu")}"
}
`
	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		"f:terramate.tm:" + runEnvConfig(`TM_TEST_TG_REGION = "us"`),
		"s:parent",
		"f:parent/terragrunt.hcl:" + tgConfig,
		"s:closest",
		"f:closest/env.tm:" + runEnvConfig(`TM_TEST_TG_REGION = "ap"`),
		"f:closest/terragrunt.hcl:" + tgConfig,
		"s:unset",
		"f:unset/env.tm:" + runEnvConfig(`TM_TEST_TG_REGION = unset`),
		"f:unset/terragrunt.hcl:" + tgConfig,
	})
	root := loadRootInRunEnv(t, s.RootDir())
	for dir, want := range map[string]string{
		"/parent":  "github.com/some/repo//us",
		"/closest": "github.com/some/repo//ap",
		"/unset":   "github.com/some/repo//eu",
	} {
		source, err := terragruntModule(t, root, dir)
		assert.NoError(t, err)
		assert.EqualStrings(t, want, source, "source of %s", dir)
	}
}

// run.env is only evaluated if Terragrunt looks up a variable that it sets.
// A variable of run.env that fails to evaluate fails the module that reads
// it, as Terramate fails to run a command in the stack, and only that one:
// there is no fallback to the environment of Terramate.
func TestTerragruntModuleOnlyEvaluatesTheRunEnvThatItReads(t *testing.T) {
	t.Parallel()

	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		"f:terramate.tm:" + runEnvConfig(`TM_TEST_TG_BROKEN = global.missing`),
		"s:noenv",
		`f:noenv/terragrunt.hcl:terraform {
  source = "github.com/some/repo"
}
`,
		"s:other",
		`f:other/terragrunt.hcl:terraform {
  source = "github.com/some/repo//${get_env("TM_TEST_TG_OTHER", "other")}"
}
`,
		"s:reads",
		`f:reads/terragrunt.hcl:terraform {
  source = "github.com/some/repo//${get_env("TM_TEST_TG_BROKEN", "default")}"
}
`,
	})
	root := loadRootInRunEnv(t, s.RootDir())

	source, err := terragruntModule(t, root, "/noenv")
	assert.NoError(t, err)
	assert.EqualStrings(t, "github.com/some/repo", source)

	source, err = terragruntModule(t, root, "/other")
	assert.NoError(t, err)
	assert.EqualStrings(t, "github.com/some/repo//other", source)

	_, err = terragruntModule(t, root, "/reads")
	assert.IsError(t, err, errors.E(config.ErrTerragruntEnv))
	assert.IsTrue(t, strings.Contains(err.Error(), "stack /reads"), "want the stack in the error, got %v", err)
	assert.IsTrue(t, strings.Contains(err.Error(), `attribute named "missing"`), "want the error of run.env, got %v", err)
}

// A module that fails to load in the environment of its stack fails, even if
// it loads in the environment of Terramate.
func TestTerragruntModuleThatFailsInTheEnvOfItsStackFails(t *testing.T) {
	t.Parallel()

	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		"f:terramate.tm:" + runEnvConfig(`TM_TEST_TG_INCLUDE = "missing"`),
		`f:include/module.hcl:terraform {
  source = "github.com/some/repo"
}
`,
		"s:stack",
		`f:stack/terragrunt.hcl:include "env" {
  path = "${get_terragrunt_dir()}/../include/${get_env("TM_TEST_TG_INCLUDE", "module")}.hcl"
}
`,
	})
	root := loadRootInRunEnv(t, s.RootDir())
	_, err := terragruntModule(t, root, "/stack")
	assert.IsTrue(t, err != nil, "want the error of the environment of the stack")
	assert.IsTrue(t, strings.Contains(err.Error(), "missing.hcl"), "want the error of the environment of the stack, got %v", err)
}

// The configuration of a stack that fails to load, and that the module of
// another stack includes, is a part of that module and not a module of its
// own, if both are loaded in the same environment. If a variable that one of
// them looks up differs, or any variable if a command of one of them runs,
// the error can come from that variable: it is an error of the stack.
func TestTerragruntModuleThatAnotherIncludesFailsIfAnEnvDiffers(t *testing.T) {
	t.Parallel()

	type testcase struct {
		name string
		// srcVar is the variable that names the file of the source,
		// with its default.
		srcVar string
		// command reads srcVar with a command instead.
		command bool
		layout  []string
		// wantError is empty if the configuration of /a is not a module.
		wantError string
	}
	for _, tc := range []testcase{
		{
			name:   "same environment",
			srcVar: `get_env("TM_TEST_TG_SRC", "src.txt")`,
		},
		{
			name:   "same run.env",
			srcVar: `get_env("TM_TEST_TG_SRC", "src.txt")`,
			layout: []string{
				"f:a/src.txt:../mod",
				"f:terramate.tm:" + runEnvConfig(`TM_TEST_TG_SRC = "missing.txt"`),
				"f:b/missing.txt:../mod",
			},
		},
		{
			name:   "run.env of the stack makes it fail",
			srcVar: `get_env("TM_TEST_TG_SRC", "src.txt")`,
			layout: []string{
				"f:a/src.txt:../mod",
				"f:a/env.tm:" + runEnvConfig(`TM_TEST_TG_SRC = "missing.txt"`),
			},
			wantError: "missing.txt",
		},
		{
			name:   "run.env of the module that includes it makes the include load",
			srcVar: `get_env("TM_TEST_TG_SRC", "missing.txt")`,
			layout: []string{
				"f:a/src.txt:../mod",
				"f:b/env.tm:" + runEnvConfig(`TM_TEST_TG_SRC = "src.txt"`),
			},
			wantError: "missing.txt",
		},
		{
			name:    "command in the same run.env",
			command: true,
			layout: []string{
				"f:a/src.txt:../mod",
				"f:terramate.tm:" + runEnvConfig(`TM_TEST_TG_SRC = "missing.txt"`),
				"f:b/missing.txt:../mod",
			},
		},
		{
			name:    "command reads the run.env of the stack that makes it fail",
			command: true,
			layout: []string{
				"f:a/src.txt:../mod",
				"f:a/env.tm:" + runEnvConfig(`TM_TEST_TG_SRC = "missing.txt"`),
			},
			wantError: "missing.txt",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srcVar := tc.srcVar
			if tc.command {
				srcVar = envSpyCall(t, "TM_TEST_TG_SRC", "src.txt")
			}
			s := sandbox.NoGit(t, true)
			s.BuildTree(append([]string{
				"s:a",
				`f:a/terragrunt.hcl:terraform {
  source = trimspace(file("${get_terragrunt_dir()}/${` + srcVar + `}"))
}
`,
				"s:b",
				"f:b/src.txt:../mod",
				`f:b/terragrunt.hcl:include "a" {
  path = "../a/terragrunt.hcl"
}
`,
			}, tc.layout...))
			root := loadRootInRunEnv(t, s.RootDir())

			source, err := terragruntModule(t, root, "/b")
			assert.NoError(t, err)
			assert.EqualStrings(t, "../mod", source)

			tree, ok := root.Lookup(project.NewPath("/a"))
			assert.IsTrue(t, ok, "stack /a not found")
			mod, err := tree.TerragruntModule()
			if tc.wantError == "" {
				assert.NoError(t, err)
				assert.IsTrue(t, mod == nil, "the configuration of /a is a part of the module of /b")
				return
			}
			assert.IsTrue(t, err != nil, "want the error of /a")
			assert.IsTrue(t, strings.Contains(err.Error(), tc.wantError), "want the error of /a, got %v", err)
		})
	}
}

// stsAccounts are the accounts of the access keys that the AWS server of the
// tests knows.
var stsAccounts = map[string]string{
	"AKIAPROCESS": "000000000000",
	"AKIASTACKA":  "111111111111",
	"AKIASTACKB":  "222222222222",
}

// fakeSTS answers sts:GetCallerIdentity with the account of the access key
// that signs the call, and counts the calls by access key.
type fakeSTS struct {
	mu    sync.Mutex
	calls map[string]int
}

func (f *fakeSTS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m := regexp.MustCompile(`Credential=([^/]+)/`).FindStringSubmatch(r.Header.Get("Authorization"))
	if m == nil {
		http.Error(w, "unsigned call", http.StatusForbidden)
		return
	}
	key := m[1]
	f.mu.Lock()
	f.calls[key]++
	f.mu.Unlock()
	account, ok := stsAccounts[key]
	if !ok {
		http.Error(w, "unknown key "+key, http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/xml")
	_, _ = fmt.Fprintf(w, `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">`+
		`<GetCallerIdentityResult><Arn>arn:aws:iam::%[1]s:user/tester</Arn><UserId>AIDATESTER</UserId>`+
		`<Account>%[1]s</Account></GetCallerIdentityResult>`+
		`<ResponseMetadata><RequestId>test</RequestId></ResponseMetadata></GetCallerIdentityResponse>`, account)
}

// Each stack calls AWS with the profile that its run.env selects: once for
// each profile, and not with the profile of Terramate, which no stack uses.
//
// The test sets the environment of the process, so it does not run in
// parallel.
func TestTerragruntModuleCallsAWSWithTheProfileOfItsStack(t *testing.T) {
	sts := &fakeSTS{calls: map[string]int{}}
	srv := httptest.NewServer(sts)
	t.Cleanup(srv.Close)

	s := sandbox.NoGit(t, true)
	credentials := filepath.Join(s.RootDir(), "aws-credentials")
	assert.NoError(t, os.WriteFile(credentials, []byte(`[process]
aws_access_key_id = AKIAPROCESS
aws_secret_access_key = secret

[a]
aws_access_key_id = AKIASTACKA
aws_secret_access_key = secret

[b]
aws_access_key_id = AKIASTACKB
aws_secret_access_key = secret
`), 0o600))
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "AWS_") {
			t.Setenv(name, "")
			assert.NoError(t, os.Unsetenv(name))
		}
	}
	t.Setenv("AWS_PROFILE", "process")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", credentials)
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(s.RootDir(), "aws-config-missing"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_REGION", "eu-central-1")
	t.Setenv("AWS_ENDPOINT_URL_STS", srv.URL)

	const tgConfig = `terraform {
  source = "github.com/some/repo//${get_aws_account_id()}"
}
`
	s.BuildTree([]string{
		"s:a1",
		"f:a1/env.tm:" + runEnvConfig(`AWS_PROFILE = "a"`),
		"f:a1/terragrunt.hcl:" + tgConfig,
		"s:a2",
		"f:a2/env.tm:" + runEnvConfig(`AWS_PROFILE = "a"`),
		"f:a2/terragrunt.hcl:" + tgConfig,
		"s:b",
		"f:b/env.tm:" + runEnvConfig(`AWS_PROFILE = "b"`),
		"f:b/terragrunt.hcl:" + tgConfig,
	})
	root := loadRootInRunEnv(t, s.RootDir())
	for dir, account := range map[string]string{
		"/a1": "111111111111",
		"/a2": "111111111111",
		"/b":  "222222222222",
	} {
		source, err := terragruntModule(t, root, dir)
		assert.NoError(t, err)
		assert.EqualStrings(t, "github.com/some/repo//"+account, source, "source of %s", dir)
	}
	sts.mu.Lock()
	defer sts.mu.Unlock()
	assert.EqualInts(t, 1, sts.calls["AKIASTACKA"], "calls with the profile a")
	assert.EqualInts(t, 1, sts.calls["AKIASTACKB"], "calls with the profile b")
	assert.EqualInts(t, 0, sts.calls["AKIAPROCESS"], "calls with the profile of Terramate")
}
