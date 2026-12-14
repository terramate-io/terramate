// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package tg_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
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
		if strings.HasPrefix(name, "AWS_") || strings.HasPrefix(name, "TG_IAM_") ||
			strings.HasPrefix(name, "TERRAGRUNT_IAM_") {
			if err := os.Unsetenv(name); err != nil {
				return err
			}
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
// iam:ListAccountAliases, and counts the calls. It also lets IAM roles be
// assumed, and answers a call with the credentials of a role with the
// identity of the role.
type fakeAWS struct {
	srv *httptest.Server

	mu    sync.Mutex
	calls map[string]int
	roles []fakeAWSRole
}

// fakeAWSRole is a call that assumes an IAM role.
type fakeAWSRole struct {
	// accessKeyID is the key that signs the call. It is empty for a call
	// with a web identity token, which is not signed.
	accessKeyID string
	arn         string
	session     string
	duration    string
	token       string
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

// sharedFakeAWS returns an AWS server that the tests share.
var sharedFakeAWS = sync.OnceValue(func() *fakeAWS {
	f := &fakeAWS{calls: map[string]int{}}
	f.srv = httptest.NewServer(f.handler(false))
	return f
})

// fakeRoleKeyPrefix starts the key ID of the credentials of an assumed role.
const fakeRoleKeyPrefix = "ASIATEST."

// signingKeyID returns the ID of the key that signs the request.
func signingKeyID(r *http.Request) string {
	_, credential, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
	id, _, _ := strings.Cut(credential, "/")
	return id
}

// handler answers the calls to AWS and counts them.
func (f *fakeAWS) handler(fail bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		action := r.Form.Get("Action")
		accessKeyID := signingKeyID(r)
		f.mu.Lock()
		f.calls[action]++
		if arn := r.Form.Get("RoleArn"); arn != "" {
			f.roles = append(f.roles, fakeAWSRole{
				accessKeyID: accessKeyID,
				arn:         arn,
				session:     r.Form.Get("RoleSessionName"),
				duration:    r.Form.Get("DurationSeconds"),
				token:       r.Form.Get("WebIdentityToken"),
			})
		}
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
		case "AssumeRole", "AssumeRoleWithWebIdentity":
			// The key ID tells the account and the name of the role.
			arn := strings.Split(r.Form.Get("RoleArn"), ":")
			if len(arn) != 6 {
				http.Error(w, "the role is no ARN", http.StatusBadRequest)
				return
			}
			_, _ = fmt.Fprintf(w, `<%[1]sResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><%[1]sResult>`+
				`<Credentials><AccessKeyId>%[2]s%[3]s.%[4]s</AccessKeyId><SecretAccessKey>secret</SecretAccessKey>`+
				`<SessionToken>token</SessionToken><Expiration>2099-01-01T00:00:00Z</Expiration></Credentials>`+
				`</%[1]sResult><ResponseMetadata><RequestId>test</RequestId></ResponseMetadata></%[1]sResponse>`,
				action, fakeRoleKeyPrefix, arn[4], strings.TrimPrefix(arn[5], "role/"))
		case "GetCallerIdentity":
			if role, ok := strings.CutPrefix(accessKeyID, fakeRoleKeyPrefix); ok {
				account, name, _ := strings.Cut(role, ".")
				_, _ = fmt.Fprintf(w, `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">`+
					`<GetCallerIdentityResult><Arn>arn:aws:sts::%[1]s:assumed-role/%[2]s/session</Arn>`+
					`<UserId>AROATEST:session</UserId><Account>%[1]s</Account></GetCallerIdentityResult>`+
					`<ResponseMetadata><RequestId>test</RequestId></ResponseMetadata></GetCallerIdentityResponse>`,
					account, name)
				return
			}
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

// profileEnv returns the environment of Terragrunt that calls the server with
// the credentials of the shared credentials file. Terragrunt assumes no IAM
// role to read a configuration if the environment has the access key.
func (f *fakeAWS) profileEnv(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	config, credentials := filepath.Join(dir, "config"), filepath.Join(dir, "credentials")
	assert.NoError(t, os.WriteFile(config, []byte("[default]\nregion = eu-central-1\n"), 0o600))
	assert.NoError(t, os.WriteFile(credentials,
		[]byte("[default]\naws_access_key_id = AKIAPROFILE\naws_secret_access_key = secret\n"), 0o600))
	return map[string]string{
		"AWS_CONFIG_FILE":             config,
		"AWS_SHARED_CREDENTIALS_FILE": credentials,
		"AWS_REGION":                  "eu-central-1",
		"AWS_ENDPOINT_URL_STS":        f.srv.URL,
		"AWS_ENDPOINT_URL_IAM":        f.srv.URL,
	}
}

// assumedRoles returns the calls that assumed an IAM role.
func (f *fakeAWS) assumedRoles() []fakeAWSRole {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.roles)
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
			// Terragrunt 0.88.0 and later assume no role to read a
			// configuration if the environment has the access key.
			name: "configuration with an IAM role and the access key in the environment",
			layout: []string{
				`f:mod/terragrunt.hcl:terraform {
  source = "https://some.etc/${get_aws_account_id()}"
}

iam_role = "arn:aws:iam::210987654321:role/deployer"
`,
			},
			wantSource:        "https://some.etc/123456789012",
			wantIdentityCalls: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			aws := newFakeAWS(t, false)
			s := sandbox.NoGit(t, true)
			s.BuildTree(tc.layout)

			mod, ok, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/mod"), "terragrunt.hcl", true,
				tg.Env{Vars: aws.env()})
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
			"terragrunt.hcl", false, tg.Env{Vars: vars})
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
				tg.Env{Vars: vars})
			if tc.wantError != "" {
				assertErrorContains(t, err, tc.wantError)
				return
			}
			assert.NoError(t, err)
			assert.EqualStrings(t, tc.want, mod.Source)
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
			tg.Env{Vars: vars})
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

}

// assertErrorContains asserts that err is an error whose message contains
// str.
func assertErrorContains(t *testing.T, err error, str string) {
	t.Helper()
	assert.IsTrue(t, err != nil && strings.Contains(err.Error(), str),
		"want an error containing %q, got %v", str, err)
}

// Terragrunt assumes the IAM role of a configuration before it calls AWS for
// it, so the identity is the one of the role.
func TestExtractorAssumesTheIAMRoleThatTerragruntAssumes(t *testing.T) {
	t.Parallel()

	const (
		accountSource = `
terraform {
  source = "https://some.etc/${get_aws_account_id()}"
}
`
		roleA = `iam_role = "arn:aws:iam::111111111111:role/a"
`
		roleB = `iam_role = "arn:aws:iam::222222222222:role/b"
`
		baseAccount = "https://some.etc/" + testAWSAccount
		accountA    = "https://some.etc/111111111111"
		accountB    = "https://some.etc/222222222222"
		accountEnv  = "https://some.etc/333333333333"
		envRole     = "arn:aws:iam::333333333333:role/env"
	)
	includeOf := func(name, more string) string {
		return `include "` + name + `" {
  path = "../` + name + `.hcl"
` + more + `}
`
	}

	type testcase struct {
		name   string
		layout []string
		// env is set in addition to the environment with a profile.
		env        map[string]string
		wantSource string
		// wantRoles are the roles that are assumed. The session is only
		// compared if it is set, as its default is another one each time.
		wantRoles     []fakeAWSRole
		wantDependsOn []string
		wantError     string
		// wantSessionLike matches the names of the sessions.
		wantSessionLike string
	}
	assumed := func(arn string) fakeAWSRole {
		return fakeAWSRole{accessKeyID: "AKIAPROFILE", arn: arn, duration: "3600"}
	}
	a, b := assumed("arn:aws:iam::111111111111:role/a"), assumed("arn:aws:iam::222222222222:role/b")

	for _, tc := range []testcase{
		{
			name:       "role of the configuration",
			layout:     []string{`f:mod/terragrunt.hcl:` + roleA + accountSource},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{a},
		},
		{
			// Terragrunt passes the session name and the duration of the
			// configuration only to the role that it runs the unit with.
			name: "session name and duration of the configuration",
			layout: []string{`f:mod/terragrunt.hcl:` + roleA + accountSource + `
iam_assume_role_session_name = "session"
iam_assume_role_duration     = 1800
`},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{a},
		},
		{
			name: "role of an include",
			layout: []string{
				`f:a.hcl:` + roleA,
				`f:mod/terragrunt.hcl:` + includeOf("a", "") + accountSource,
			},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{a},
		},
		{
			name: "role of an include that is not merged",
			layout: []string{
				`f:a.hcl:` + roleA,
				`f:mod/terragrunt.hcl:` + includeOf("a", "merge_strategy = \"no_merge\"\n") + accountSource,
			},
			wantSource: baseAccount,
		},
		{
			name: "role of the last include wins",
			layout: []string{
				`f:a.hcl:` + roleA,
				`f:b.hcl:` + roleB,
				`f:mod/terragrunt.hcl:` + includeOf("b", "") + includeOf("a", "") + accountSource,
			},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{a},
		},
		{
			name: "role of the configuration wins over the one of an include",
			layout: []string{
				`f:a.hcl:` + roleA,
				`f:mod/terragrunt.hcl:` + includeOf("a", "") + roleB + accountSource,
			},
			wantSource: accountB,
			wantRoles:  []fakeAWSRole{b},
		},
		{
			name: "empty role of the configuration does not override the one of an include",
			layout: []string{
				`f:a.hcl:` + roleA,
				`f:mod/terragrunt.hcl:` + includeOf("a", "") + "iam_role = \"\"\n" + accountSource,
			},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{a},
		},
		{
			name: "null role of the configuration does not override the one of an include",
			layout: []string{
				`f:a.hcl:` + roleA,
				`f:mod/terragrunt.hcl:` + includeOf("a", "") + "iam_role = null\n" + accountSource,
			},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{a},
		},
		{
			// An included file only has the role that it sets itself.
			name: "include that calls AWS does not have the role of the configuration",
			layout: []string{
				`f:a.hcl:` + accountSource,
				`f:mod/terragrunt.hcl:` + includeOf("a", "") + roleB,
			},
			wantSource: baseAccount,
		},
		{
			name: "role from the locals and the functions of an include",
			layout: []string{
				`f:a.hcl:locals {
  accounts = { mod = "111111111111" }
}

iam_role = "arn:aws:iam::${local.accounts[basename(get_terragrunt_dir())]}:role/a"
`,
				`f:mod/terragrunt.hcl:` + includeOf("a", "") + accountSource,
			},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{a},
		},
		{
			// The role is evaluated before it is assumed, and the locals
			// are evaluated again after.
			name: "role that uses the account id",
			layout: []string{`f:mod/terragrunt.hcl:locals {
  account = get_aws_account_id()
  roles   = { "123456789012" = "arn:aws:iam::111111111111:role/a" }
}

iam_role = lookup(local.roles, local.account, "arn:aws:iam::222222222222:role/b")

terraform {
  source = "https://some.etc/${local.account}"
}
`},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{a},
		},
		{
			name: "include path that uses the account id of the role",
			layout: []string{
				`f:root-123456789012.hcl:`,
				`f:root-222222222222.hcl:`,
				`f:mod/terragrunt.hcl:include "root" {
  path = "../root-${get_aws_account_id()}.hcl"
}
` + roleB + accountSource,
			},
			wantSource:    accountB,
			wantRoles:     []fakeAWSRole{b},
			wantDependsOn: []string{"/root-123456789012.hcl", "/root-222222222222.hcl"},
		},
		{
			name: "include path that uses the account id of the role of a later include",
			layout: []string{
				`f:b.hcl:` + roleB,
				`f:root-123456789012.hcl:`,
				`f:root-222222222222.hcl:`,
				`f:mod/terragrunt.hcl:include "root" {
  path = "../root-${get_aws_account_id()}.hcl"
}
` + includeOf("b", "") + accountSource,
			},
			wantSource:    accountB,
			wantRoles:     []fakeAWSRole{b},
			wantDependsOn: []string{"/root-123456789012.hcl", "/root-222222222222.hcl"},
		},
		{
			name: "read that uses the account id of the role",
			layout: []string{`f:mod/terragrunt.hcl:` + prjSource + roleA + `
inputs = {
  doc = file("${get_aws_account_id()}.txt")
}
`},
			wantSource:    "https://some.etc/prj",
			wantRoles:     []fakeAWSRole{a},
			wantDependsOn: []string{"/mod/111111111111.txt"},
		},
		{
			name: "configuration that is read has its own role",
			layout: []string{
				`f:read.hcl:` + roleA + `
locals {
  account = get_aws_account_id()
}
`,
				`f:mod/terragrunt.hcl:locals {
  read = read_terragrunt_config("../read.hcl")
}
` + roleB + `
terraform {
  source = "https://some.etc/${local.read.locals.account}"
}
`,
			},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{a},
		},
		{
			name: "configuration that is read does not have the role of the unit",
			layout: []string{
				`f:read.hcl:locals {
  account = get_aws_account_id()
}
`,
				`f:mod/terragrunt.hcl:locals {
  read = read_terragrunt_config("../read.hcl")
}
` + roleB + `
terraform {
  source = "https://some.etc/${local.read.locals.account}"
}
`,
			},
			wantSource: baseAccount,
		},
		{
			name: "web identity token",
			layout: []string{`f:mod/terragrunt.hcl:` + roleA + accountSource + `
iam_web_identity_token = "token"
`},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{{arn: a.arn, duration: "3600", token: "token"}},
		},
		{
			name: "web identity token of an include and the role of the configuration",
			layout: []string{
				`f:a.hcl:iam_web_identity_token = "token"`,
				`f:mod/terragrunt.hcl:` + includeOf("a", "") + roleA + accountSource,
			},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{{arn: a.arn, duration: "3600", token: "token"}},
		},
		{
			name: "web identity token in a file",
			layout: []string{
				`f:mod/token.txt:token of the file`,
				`f:mod/terragrunt.hcl:` + roleA + accountSource + `
iam_web_identity_token = "token.txt"
`,
			},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{{arn: a.arn, duration: "3600", token: "token of the file"}},
		},
		{
			name: "web identity token without a role",
			layout: []string{`f:mod/terragrunt.hcl:` + accountSource + `
iam_web_identity_token = "token"
`},
			wantSource: baseAccount,
		},
		{
			name: "role of the environment wins with its settings",
			layout: []string{`f:mod/terragrunt.hcl:` + roleA + accountSource + `
iam_web_identity_token = "token"
`},
			env: map[string]string{
				"TG_IAM_ASSUME_ROLE":              envRole,
				"TG_IAM_ASSUME_ROLE_SESSION_NAME": "env-session",
				"TG_IAM_ASSUME_ROLE_DURATION":     "900",
			},
			wantSource: accountEnv,
			wantRoles:  []fakeAWSRole{{accessKeyID: "AKIAPROFILE", arn: envRole, session: "env-session", duration: "900"}},
		},
		{
			name:   "role of the deprecated variables of the environment",
			layout: []string{`f:mod/terragrunt.hcl:` + accountSource},
			env: map[string]string{
				"TERRAGRUNT_IAM_ROLE":                     envRole,
				"TERRAGRUNT_IAM_ASSUME_ROLE_SESSION_NAME": "env-session",
				"TERRAGRUNT_IAM_ASSUME_ROLE_DURATION":     "901",
			},
			wantSource: accountEnv,
			wantRoles:  []fakeAWSRole{{accessKeyID: "AKIAPROFILE", arn: envRole, session: "env-session", duration: "901"}},
		},
		{
			name: "role of the environment is the one of a configuration that is read",
			layout: []string{
				`f:read.hcl:` + roleA + `
locals {
  account = get_aws_account_id()
}
`,
				`f:mod/terragrunt.hcl:terraform {
  source = "https://some.etc/${read_terragrunt_config("../read.hcl").locals.account}"
}
`,
			},
			env:        map[string]string{"TG_IAM_ASSUME_ROLE": envRole},
			wantSource: accountEnv,
			wantRoles:  []fakeAWSRole{assumed(envRole)},
		},
		{
			name:   "settings of the environment for the role of the configuration",
			layout: []string{`f:mod/terragrunt.hcl:` + roleA + accountSource},
			env: map[string]string{
				"TG_IAM_ASSUME_ROLE_SESSION_NAME":       "env-session",
				"TG_IAM_ASSUME_ROLE_DURATION":           "900",
				"TG_IAM_ASSUME_ROLE_WEB_IDENTITY_TOKEN": "env-token",
			},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{{arn: a.arn, session: "env-session", duration: "900", token: "env-token"}},
		},
		{
			name:      "duration of the environment that is no number",
			layout:    []string{`f:mod/terragrunt.hcl:` + roleA + accountSource},
			env:       map[string]string{"TG_IAM_ASSUME_ROLE_DURATION": "long"},
			wantError: "TG_IAM_ASSUME_ROLE_DURATION",
		},
		{
			name:       "access key of the environment without a secret",
			layout:     []string{`f:mod/terragrunt.hcl:` + roleA + accountSource},
			env:        map[string]string{"AWS_ACCESS_KEY_ID": "AKIATESTER"},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{a},
		},
		{
			name:   "access key of the environment and the role of the environment",
			layout: []string{`f:mod/terragrunt.hcl:` + accountSource},
			env: map[string]string{
				"AWS_ACCESS_KEY_ID":     "AKIATESTER",
				"AWS_SECRET_ACCESS_KEY": "secret",
				"TG_IAM_ASSUME_ROLE":    envRole,
			},
			wantSource: baseAccount,
		},
		{
			// The role of the environment wins over the one of the
			// configuration.
			name: "include path that uses the account id of the role of the environment",
			layout: []string{
				`f:root-333333333333.hcl:`,
				`f:mod/terragrunt.hcl:include "root" {
  path = "../root-${get_aws_account_id()}.hcl"
}
` + roleA + accountSource,
			},
			env:           map[string]string{"TG_IAM_ASSUME_ROLE": envRole},
			wantSource:    accountEnv,
			wantRoles:     []fakeAWSRole{assumed(envRole)},
			wantDependsOn: []string{"/root-333333333333.hcl"},
		},
		{
			name:      "role that fails",
			layout:    []string{`f:mod/terragrunt.hcl:iam_role = file("missing.txt")` + "\n" + accountSource},
			wantError: "missing.txt",
		},
		{
			name: "role that is not known",
			layout: []string{
				`f:other/terragrunt.hcl:` + prjSource,
				`f:mod/terragrunt.hcl:dependency "other" {
  config_path = "../other"
}

iam_role = dependency.other.outputs.role
` + accountSource,
			},
			wantError: "iam_role",
		},
		{
			// Terragrunt evaluates the role to read the configuration.
			name:      "role that fails in a configuration that does not need the identity",
			layout:    []string{`f:mod/terragrunt.hcl:iam_role = file("missing.txt")` + "\n" + prjSource},
			wantError: "missing.txt",
		},
		{
			// Also if the environment sets the role.
			name:      "role that fails and the role of the environment",
			layout:    []string{`f:mod/terragrunt.hcl:iam_role = file("missing.txt")` + "\n" + prjSource},
			env:       map[string]string{"TG_IAM_ASSUME_ROLE": envRole},
			wantError: "missing.txt",
		},
		{
			name: "token that fails in an include",
			layout: []string{
				`f:a.hcl:iam_web_identity_token = file("missing.txt")`,
				`f:mod/terragrunt.hcl:` + includeOf("a", "") + prjSource,
			},
			wantError: "missing.txt",
		},
		{
			name: "role that is not known and that the configuration overrides",
			layout: []string{
				`f:a.hcl:iam_role = get_working_dir() == "/somewhere" ? "arn:aws:iam::111111111111:role/a" : null`,
				`f:mod/terragrunt.hcl:` + includeOf("a", "") + roleB + accountSource,
			},
			wantSource: accountB,
			wantRoles:  []fakeAWSRole{b},
		},
		{
			// Terragrunt takes no token without a role.
			name: "token that is not known without a role",
			layout: []string{`f:mod/terragrunt.hcl:iam_web_identity_token = get_working_dir()
` + accountSource},
			wantSource: baseAccount,
		},
		{
			name: "token that is not known and the token of the environment",
			layout: []string{`f:mod/terragrunt.hcl:` + roleA + `iam_web_identity_token = get_working_dir()
` + accountSource},
			env:        map[string]string{"TG_IAM_ASSUME_ROLE_WEB_IDENTITY_TOKEN": "env-token"},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{{arn: a.arn, duration: "3600", token: "env-token"}},
		},
		{
			name: "token that is not known for a role",
			layout: []string{`f:mod/terragrunt.hcl:` + roleA + `iam_web_identity_token = get_working_dir()
` + accountSource},
			wantError: "working directory",
		},
		{
			// The role is only assumed for a value that a fact needs.
			name: "role of a configuration that does not need the identity",
			layout: []string{`f:mod/terragrunt.hcl:` + prjSource + roleA + `
inputs = {
  account = get_aws_account_id()
}
`},
			wantSource: "https://some.etc/prj",
		},
		{
			// The include is evaluated before the autoinclude file is
			// loaded, so the role is evaluated again after.
			name: "role of an autoinclude file and an include path that uses the account id",
			layout: []string{
				`f:root-123456789012.hcl:`,
				`f:mod/terragrunt.autoinclude.hcl:` + roleB,
				`f:mod/terragrunt.hcl:include "root" {
  path = "../root-${get_aws_account_id()}.hcl"
}
` + accountSource,
			},
			wantSource: accountB,
			// Terragrunt before 1.1.0 ignore the file.
			wantRoles: []fakeAWSRole{b},
		},
		{
			// The token is the value, since the unit has no such file,
			// also if the working directory of Terramate has one.
			name: "web identity token that is a file of the working directory",
			layout: []string{`f:mod/terragrunt.hcl:` + roleA + accountSource + `
iam_web_identity_token = "tg_aws_test.go"
`},
			wantSource: accountA,
			wantRoles:  []fakeAWSRole{{arn: a.arn, duration: "3600", token: "tg_aws_test.go"}},
		},
		{
			// The role is assumed once for both calls, with a session
			// name like the one of Terragrunt.
			name: "account id and alias of a role",
			layout: []string{`f:mod/terragrunt.hcl:` + roleA + `
terraform {
  source = "https://some.etc/${get_aws_account_id()}/${get_aws_account_alias()}"
}
`},
			wantSource:      accountA + "/" + testAWSAlias,
			wantRoles:       []fakeAWSRole{a},
			wantSessionLike: `^[0-9]+$`,
		},
		{
			// Terragrunt 1.1.0 and later merge the file, older versions
			// ignore it. The facts are the ones of the later versions.
			name: "role of an autoinclude file",
			layout: []string{
				`f:mod/terragrunt.autoinclude.hcl:` + roleB,
				`f:mod/terragrunt.hcl:` + roleA + accountSource,
			},
			wantSource: accountB,
			wantRoles:  []fakeAWSRole{b, a},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			aws := newFakeAWS(t, false)
			s := sandbox.NoGit(t, true)
			s.BuildTree(tc.layout)
			vars := aws.profileEnv(t)
			for name, val := range tc.env {
				vars[name] = val
			}

			mod, ok, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath("/mod"), "terragrunt.hcl", true,
				tg.Env{Vars: vars})
			if tc.wantError != "" {
				assertErrorContains(t, err, tc.wantError)
				assert.EqualInts(t, 0, len(aws.assumedRoles()))
				return
			}
			assert.NoError(t, err)
			assert.IsTrue(t, ok, "the configuration is a module")
			assert.EqualStrings(t, tc.wantSource, mod.Source)
			for _, path := range tc.wantDependsOn {
				assert.IsTrue(t, slices.Contains(mod.DependsOn.Strings(), path),
					"module depends on %s, got %v", path, mod.DependsOn.Strings())
			}
			roles := aws.assumedRoles()
			assert.EqualInts(t, len(tc.wantRoles), len(roles), "assumed roles: %+v", roles)
			for i, want := range tc.wantRoles {
				got := roles[i]
				assert.IsTrue(t, got.session != "", "the session of %s has a name", got.arn)
				if tc.wantSessionLike != "" {
					assert.IsTrue(t, regexp.MustCompile(tc.wantSessionLike).MatchString(got.session),
						"session %q is like %s", got.session, tc.wantSessionLike)
				}
				if want.session == "" {
					got.session = ""
				}
				assert.IsTrue(t, got == want, "assumed role %d: want %+v, got %+v", i, want, got)
			}
		})
	}
}

// The credentials of a role are of one role, so the result for another role
// or for none is not used.
func TestExtractorAssumesAnIAMRoleOncePerRole(t *testing.T) {
	t.Parallel()

	aws := newFakeAWS(t, false)
	s := sandbox.NoGit(t, true)
	var layout []string
	const modules = 6
	want := func(i int) string {
		return []string{"111111111111", "222222222222", testAWSAccount}[i%3]
	}
	for i := 0; i < modules; i++ {
		role := ""
		if want(i) != testAWSAccount {
			role = `iam_role = "arn:aws:iam::` + want(i) + `:role/deployer"`
		}
		layout = append(layout, fmt.Sprintf(`f:mod%d/terragrunt.hcl:terraform {
  source = "https://some.etc/${get_aws_account_id()}/%d"
}
%s
`, i, i, role))
	}
	s.BuildTree(layout)

	vars := aws.profileEnv(t)
	for i := 0; i < modules; i++ {
		mod, _, err := tg.LoadModuleWithEnv(s.RootDir(), project.NewPath(fmt.Sprintf("/mod%d", i)),
			"terragrunt.hcl", false, tg.Env{Vars: vars})
		assert.NoError(t, err)
		assert.EqualStrings(t, fmt.Sprintf("https://some.etc/%s/%d", want(i), i), mod.Source)
	}
	assert.EqualInts(t, 2, len(aws.assumedRoles()))
	assert.EqualInts(t, 3, aws.count("GetCallerIdentity"))
}
