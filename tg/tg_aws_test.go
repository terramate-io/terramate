// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/madlambda/spells/assert"
	"github.com/terramate-io/terramate/project"
	"github.com/terramate-io/terramate/test/sandbox"
	"github.com/terramate-io/terramate/tg"
)

// The identity that the AWS server of the tests answers with.
const (
	testAWSAccount = "123456789012"
	testAWSArn     = "arn:aws:iam::123456789012:user/tester"
	testAWSUserID  = "AIDATESTER"
	testAWSAlias   = "test-alias"
)

// isolateFromAWS removes the AWS settings of the environment of the tests,
// so that a test that does not call the AWS server of the tests finds no
// credentials and fails fast, and never calls AWS.
func isolateFromAWS() error {
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "AWS_") {
			if err := os.Unsetenv(name); err != nil {
				return err
			}
		}
	}
	for _, name := range []string{"TG_IAM_ASSUME_ROLE", "TERRAGRUNT_IAM_ROLE"} {
		if err := os.Unsetenv(name); err != nil {
			return err
		}
	}
	missing := filepath.Join(os.TempDir(), "terramate-tg-test-no-aws-config")
	for name, val := range map[string]string{
		"AWS_CONFIG_FILE":             missing,
		"AWS_SHARED_CREDENTIALS_FILE": missing,
		"AWS_EC2_METADATA_DISABLED":   "true",
	} {
		if err := os.Setenv(name, val); err != nil {
			return err
		}
	}
	return nil
}

// fakeAWS is an AWS server that answers sts:GetCallerIdentity and
// iam:ListAccountAliases, and counts the calls.
type fakeAWS struct {
	srv *httptest.Server

	mu    sync.Mutex
	calls map[string]int
}

// newFakeAWS starts an AWS server. If fail is set, it answers every call
// with an error.
func newFakeAWS(t *testing.T, fail bool) *fakeAWS {
	t.Helper()
	f := &fakeAWS{calls: map[string]int{}}
	f.srv = httptest.NewServer(f.handler(fail))
	t.Cleanup(f.srv.Close)
	return f
}

// handler answers the calls to AWS and counts them.
func (f *fakeAWS) handler(fail bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		action := r.Form.Get("Action")
		f.mu.Lock()
		f.calls[action]++
		f.mu.Unlock()

		w.Header().Set("Content-Type", "text/xml")
		if fail {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `<ErrorResponse><Error><Type>Sender</Type>`+
				`<Code>InvalidClientTokenId</Code><Message>The security token included in the request is invalid.</Message>`+
				`</Error><RequestId>test</RequestId></ErrorResponse>`)
			return
		}
		switch action {
		case "GetCallerIdentity":
			_, _ = fmt.Fprintf(w, `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">`+
				`<GetCallerIdentityResult><Arn>%s</Arn><UserId>%s</UserId><Account>%s</Account></GetCallerIdentityResult>`+
				`<ResponseMetadata><RequestId>test</RequestId></ResponseMetadata></GetCallerIdentityResponse>`,
				testAWSArn, testAWSUserID, testAWSAccount)
		case "ListAccountAliases":
			_, _ = fmt.Fprintf(w, `<ListAccountAliasesResponse xmlns="https://iam.amazonaws.com/doc/2010-05-08/">`+
				`<ListAccountAliasesResult><IsTruncated>false</IsTruncated>`+
				`<AccountAliases><member>%s</member></AccountAliases></ListAccountAliasesResult>`+
				`<ResponseMetadata><RequestId>test</RequestId></ResponseMetadata></ListAccountAliasesResponse>`,
				testAWSAlias)
		default:
			http.Error(w, "unexpected action "+action, http.StatusBadRequest)
		}
	})
}

// env returns the environment of Terragrunt that calls the server with
// static credentials.
func (f *fakeAWS) env() map[string]string {
	return map[string]string{
		"AWS_ACCESS_KEY_ID":     "AKIATESTER",
		"AWS_SECRET_ACCESS_KEY": "secret",
		"AWS_REGION":            "eu-central-1",
		"AWS_ENDPOINT_URL_STS":  f.srv.URL,
		"AWS_ENDPOINT_URL_IAM":  f.srv.URL,
	}
}

// count returns how often the action was called.
func (f *fakeAWS) count(action string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[action]
}

func TestExtractorCallsAWSForTheValuesThatFactsNeed(t *testing.T) {
	t.Parallel()

	type testcase struct {
		name   string
		layout []string

		wantSource           string
		wantDependencyBlocks []string
		wantDependsOn        []string
		wantUndetermined     []string
		wantIdentityCalls    int
		wantAliasCalls       int
	}

	for _, tc := range []testcase{
		{
			name: "source that uses the account id",
			layout: []string{
				`f:modules/123456789012/main.tf:`,
				`f:mod/terragrunt.hcl:terraform {
  source = "../modules//${get_aws_account_id()}"
}
`,
			},
			wantSource:        "../modules//123456789012",
			wantIdentityCalls: 1,
		},
		{
			name: "source that uses a local that uses the account id",
			layout: []string{
				`f:mod/terragrunt.hcl:locals {
  account = get_aws_account_id()
}

terraform {
  source = "https://some.etc/${local.account}"
}
`,
			},
			wantSource:        "https://some.etc/123456789012",
			wantIdentityCalls: 1,
		},
		{
			// The functions of the caller identity make one call.
			name: "dependencies that use the caller identity",
			layout: []string{
				`f:mod/terragrunt.hcl:` + prjSource + `
dependency "user" {
  config_path = "../${get_aws_caller_identity_user_id()}"
}

dependency "arn" {
  config_path = "../${split("/", get_aws_caller_identity_arn())[1]}"
}

dependency "account" {
  config_path = "../${get_aws_account_id()}"
}
`,
			},
			wantSource:           "https://some.etc/prj",
			wantDependencyBlocks: []string{"/123456789012", "/AIDATESTER", "/tester"},
			wantIdentityCalls:    1,
		},
		{
			name: "include whose path uses the account alias",
			layout: []string{
				`f:test-alias.hcl:` + prjSource,
				`f:mod/terragrunt.hcl:include "root" {
  path = "${get_terragrunt_dir()}/../${get_aws_account_alias()}.hcl"
}
`,
			},
			wantSource:     "https://some.etc/prj",
			wantDependsOn:  []string{"/test-alias.hcl"},
			wantAliasCalls: 1,
		},
		{
			// Terragrunt calls AWS for the path, so Terramate does too.
			name: "read whose path uses the account id",
			layout: []string{
				`f:mod/terragrunt.hcl:` + prjSource + `
locals {
  account = get_aws_account_id()
}

inputs = {
  doc = file("${local.account}.txt")
}
`,
			},
			wantSource:        "https://some.etc/prj",
			wantDependsOn:     []string{"/mod/123456789012.txt"},
			wantIdentityCalls: 1,
		},
		{
			// The identity is not needed to tell what the module reads.
			name: "locals and inputs that use the identity",
			layout: []string{
				`f:mod/terragrunt.hcl:` + prjSource + `
locals {
  account = get_aws_account_id()
  alias   = get_aws_account_alias()
}

inputs = {
  arn  = get_aws_caller_identity_arn()
  user = get_aws_caller_identity_user_id()
  doc  = file("doc.txt")
}
`,
			},
			wantSource:    "https://some.etc/prj",
			wantDependsOn: []string{"/mod/doc.txt"},
		},
		{
			// Without the identity, the fallback may be read.
			name: "identity in an argument of try before a read",
			layout: []string{
				`f:mod/terragrunt.hcl:` + prjSource + `
inputs = {
  doc = try(get_aws_account_id(), file("fallback.txt"))
}
`,
			},
			wantSource:    "https://some.etc/prj",
			wantDependsOn: []string{"/mod/fallback.txt"},
		},
		{
			// The facts got the identity, so it is known in the sweep.
			name: "identity that a fact and the path of a read depend on",
			layout: []string{
				`f:mod/terragrunt.hcl:terraform {
  source = "https://some.etc/${get_aws_account_id()}"
}

inputs = {
  doc = file("${get_aws_account_id()}.txt")
}
`,
			},
			wantSource:        "https://some.etc/123456789012",
			wantDependsOn:     []string{"/mod/123456789012.txt"},
			wantIdentityCalls: 1,
		},
		{
			// Terragrunt assumes the role before it calls AWS, so the
			// identity is the one of the role. Terramate does not assume it.
			name: "configuration that assumes an IAM role",
			layout: []string{
				`f:mod/terragrunt.hcl:` + prjSource + `
iam_role = "arn:aws:iam::210987654321:role/deployer"

inputs = {
  doc = file("${get_aws_account_id()}.txt")
}
`,
			},
			wantSource:       "https://some.etc/prj",
			wantUndetermined: []string{"Terramate does not assume the IAM role that Terragrunt assumes to call AWS"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			aws := newFakeAWS(t, false)
			s := sandbox.NoGit(t, true)
			s.BuildTree(tc.layout)

			mod, ok, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/mod"), "terragrunt.hcl", true,
				testEnv{Vars: aws.env()}.tg())
			assert.NoError(t, err)
			assert.IsTrue(t, ok, "the configuration is a module")
			assert.EqualStrings(t, tc.wantSource, mod.Source)
			assert.EqualStrings(t, strings.Join(tc.wantDependencyBlocks, ","),
				strings.Join(mod.DependencyBlocks.Strings(), ","))
			for _, path := range tc.wantDependsOn {
				assert.IsTrue(t, slices.Contains(mod.DependsOn.Strings(), path),
					"module depends on %s, got %v", path, mod.DependsOn.Strings())
			}
			var reasons []string
			for _, u := range mod.UndeterminedReads {
				reasons = append(reasons, u.Reason)
			}
			assert.EqualStrings(t, strings.Join(tc.wantUndetermined, "\n"), strings.Join(reasons, "\n"))
			assert.EqualInts(t, tc.wantIdentityCalls, aws.count("GetCallerIdentity"))
			assert.EqualInts(t, tc.wantAliasCalls, aws.count("ListAccountAliases"))
		})
	}
}

// The identity does not change while Terramate runs, so AWS is called once
// for each environment, not once for each module.
func TestExtractorCallsAWSOncePerEnvironment(t *testing.T) {
	t.Parallel()

	aws := newFakeAWS(t, false)
	s := sandbox.NoGit(t, true)
	var layout []string
	const modules = 5
	for i := 0; i < modules; i++ {
		layout = append(layout, fmt.Sprintf(`f:mod%d/terragrunt.hcl:terraform {
  source = "https://some.etc/${get_aws_account_id()}/%d"
}

dependency "user" {
  config_path = "../${get_aws_caller_identity_user_id()}"
}
`, i, i))
	}
	s.BuildTree(layout)

	load := func(i int, vars map[string]string) {
		t.Helper()
		mod, ok, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath(fmt.Sprintf("/mod%d", i)),
			"terragrunt.hcl", false, testEnv{Vars: vars}.tg())
		assert.NoError(t, err)
		assert.IsTrue(t, ok, "the configuration is a module")
		assert.EqualStrings(t, fmt.Sprintf("https://some.etc/%s/%d", testAWSAccount, i), mod.Source)
	}
	for i := 0; i < modules; i++ {
		load(i, aws.env())
	}
	assert.EqualInts(t, 1, aws.count("GetCallerIdentity"))

	// Other credentials are another identity.
	other := aws.env()
	other["AWS_ACCESS_KEY_ID"] = "AKIAOTHER"
	for i := 0; i < modules; i++ {
		load(i, other)
	}
	assert.EqualInts(t, 2, aws.count("GetCallerIdentity"))
}

// A call to AWS that fails fails the function, as in Terragrunt: a value
// that a fact needs fails the load, and try takes the fallback.
func TestExtractorFailsOnACallToAWSThatFails(t *testing.T) {
	t.Parallel()

	const source = `terraform {
  source = "https://some.etc/${get_aws_account_id()}"
}
`
	const trySource = `terraform {
  source = "https://some.etc/${try(get_aws_account_id(), "fallback")}"
}
`
	type testcase struct {
		name string
		// fail tells the server to fail. Without a server, there are no
		// credentials.
		fail      bool
		noServer  bool
		config    string
		want      string
		wantError string
	}
	for _, tc := range []testcase{
		{
			name:      "source with an error of AWS",
			fail:      true,
			config:    source,
			wantError: "InvalidClientTokenId",
		},
		{
			name:     "source without credentials",
			noServer: true,
			config:   source,
			// The test environment has no credentials.
			wantError: "calling AWS for get_aws_account_id",
		},
		{
			name:   "source with try and an error of AWS",
			fail:   true,
			config: trySource,
			want:   "https://some.etc/fallback",
		},
		{
			name:     "source with try and without credentials",
			noServer: true,
			config:   trySource,
			want:     "https://some.etc/fallback",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var vars map[string]string
			aws := newFakeAWS(t, tc.fail)
			if !tc.noServer {
				vars = aws.env()
			}
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{`f:mod/terragrunt.hcl:` + tc.config})
			mod, _, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/mod"), "terragrunt.hcl", false,
				testEnv{Vars: vars}.tg())
			if tc.wantError != "" {
				assertErrorContains(t, err, tc.wantError)
				return
			}
			assert.NoError(t, err)
			assert.EqualStrings(t, tc.want, mod.Source)
		})
	}
}

// An environment that cannot be evaluated fails the load before AWS is
// called: the settings of the call would not be the ones of Terragrunt.
func TestExtractorDoesNotCallAWSIfTheEnvironmentFails(t *testing.T) {
	t.Parallel()

	for _, config := range []string{
		`terraform {
  source = "https://some.etc/${get_aws_account_id()}"
}
`,
		`terraform {
  source = "https://some.etc/${try(get_aws_account_id(), "fallback")}"
}
`,
	} {
		aws := newFakeAWS(t, false)
		vars := aws.env()
		env := tg.Env{
			LookupEnv: func(name string) (string, bool, error) {
				if name == "AWS_REGION" {
					return "", false, errors.New("the environment fails")
				}
				val, ok := vars[name]
				return val, ok, nil
			},
		}
		s := sandbox.NoGit(t, true)
		s.BuildTree([]string{`f:mod/terragrunt.hcl:` + config})
		_, _, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/mod"), "terragrunt.hcl", false, env)
		assertErrorContains(t, err, "the environment fails")
		assert.EqualInts(t, 0, aws.count("GetCallerIdentity"), "calls to AWS with:\n%s", config)
	}
}

// A call to AWS that fails, in the path of a read of the locals or the
// inputs, leaves the path undetermined, which fails change detection.
func TestExtractorLeavesAReadUndeterminedOnACallToAWSThatFails(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		config string
		// unreachable tells to call an endpoint where no server listens,
		// instead of a server that fails the call.
		unreachable bool
		wantReason  string
	}{
		{
			name:        "read path of locals with an unreachable endpoint",
			unreachable: true,
			wantReason:  "calling AWS for get_aws_account_id",
			config: prjSource + `
locals {
  doc = file("${get_aws_account_id()}.txt")
}
`,
		},
		{
			name:       "read path of locals",
			wantReason: "InvalidClientTokenId",
			config: prjSource + `
locals {
  doc = file("${get_aws_account_id()}.txt")
}
`,
		},
		{
			name:       "read path of inputs",
			wantReason: "InvalidClientTokenId",
			config: prjSource + `
inputs = {
  doc = file("${get_aws_account_id()}.txt")
}
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			aws := newFakeAWS(t, true)
			vars := aws.env()
			if tc.unreachable {
				// The AWS SDK retries the call, which takes a few
				// seconds.
				aws.srv.Close()
			}
			s := sandbox.NoGit(t, true)
			s.BuildTree([]string{`f:mod/terragrunt.hcl:` + tc.config})
			mod, ok, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/mod"), "terragrunt.hcl", false,
				testEnv{Vars: vars}.tg())
			assert.NoError(t, err)
			assert.IsTrue(t, ok, "the configuration is a module")
			assert.EqualInts(t, 1, len(mod.UndeterminedReads), "undetermined reads: %v", mod.UndeterminedReads)
			assert.IsTrue(t, strings.Contains(mod.UndeterminedReads[0].Reason, tc.wantReason),
				"want a reason containing %q, got %q", tc.wantReason, mod.UndeterminedReads[0].Reason)
		})
	}
}

// The AWS SDK takes its settings from the environment of the process.
// Terramate passes to it the ones that the environment of Terragrunt changes,
// and the module looks them up, so that it is loaded again in the
// environment of a stack that sets them.
func TestExtractorCallsAWSInTheEnvironmentOfTerragrunt(t *testing.T) {
	t.Parallel()

	aws := newFakeAWS(t, false)
	s := sandbox.NoGit(t, true)
	s.BuildTree([]string{
		`f:mod/terragrunt.hcl:terraform {
  source = "https://some.etc/${get_aws_account_id()}"
}
`,
		`f:aws/config:[profile tester]
region = eu-west-1
`,
		`f:aws/credentials:[tester]
aws_access_key_id = AKIAPROFILE
aws_secret_access_key = secret
`,
	})
	load := func(vars map[string]string) (*tg.Module, error) {
		t.Helper()
		mod, _, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/mod"), "terragrunt.hcl", false,
			testEnv{Vars: vars}.tg())
		return mod, err
	}

	// The credentials of a profile of the shared files.
	vars := map[string]string{
		"AWS_PROFILE":                 "tester",
		"AWS_CONFIG_FILE":             filepath.Join(s.RootDir(), "aws", "config"),
		"AWS_SHARED_CREDENTIALS_FILE": filepath.Join(s.RootDir(), "aws", "credentials"),
		"AWS_ENDPOINT_URL":            aws.srv.URL,
	}
	mod, err := load(vars)
	assert.NoError(t, err)
	assert.EqualStrings(t, "https://some.etc/"+testAWSAccount, mod.Source)
	assert.EqualInts(t, 1, aws.count("GetCallerIdentity"))
	for _, name := range []string{
		"AWS_ACCESS_KEY_ID", "AWS_CONFIG_FILE", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_STS",
		"AWS_PROFILE", "AWS_REGION", "AWS_ROLE_ARN", "AWS_SHARED_CREDENTIALS_FILE", "TG_IAM_ASSUME_ROLE",
	} {
		assert.IsTrue(t, slices.Contains(mod.Env, name), "the module looks up %s, got %v", name, mod.Env)
	}

	// A profile that is not in the shared files fails.
	vars["AWS_PROFILE"] = "unknown"
	_, err = load(vars)
	assertErrorContains(t, err, "unknown")

	// A variable that Terramate cannot pass to the AWS SDK makes the
	// identity unknown.
	vars["AWS_PROFILE"] = "tester"
	vars["AWS_ROLE_ARN"] = "arn:aws:iam::210987654321:role/deployer"
	_, err = load(vars)
	assertErrorContains(t, err,
		"Terramate cannot call AWS with the variable AWS_ROLE_ARN of the environment of Terragrunt")

	// So does the role of --iam-assume-role.
	vars = aws.env()
	vars["TG_IAM_ASSUME_ROLE"] = "arn:aws:iam::210987654321:role/deployer"
	_, err = load(vars)
	assertErrorContains(t, err,
		"Terramate does not assume the IAM role that Terragrunt assumes to call AWS")
	assert.EqualInts(t, 1, aws.count("GetCallerIdentity"))
}

// assertErrorContains asserts that err is an error whose message contains
// str.
func assertErrorContains(t *testing.T, err error, str string) {
	t.Helper()
	assert.IsTrue(t, err != nil && strings.Contains(err.Error(), str),
		"want an error containing %q, got %v", str, err)
}
