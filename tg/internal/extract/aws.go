// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// The functions of Terragrunt that return the AWS identity of the
// credentials that Terragrunt runs with.
const (
	funcGetAWSAccountID            = "get_aws_account_id"
	funcGetAWSAccountAlias         = "get_aws_account_alias"
	funcGetAWSCallerIdentityArn    = "get_aws_caller_identity_arn"
	funcGetAWSCallerIdentityUserID = "get_aws_caller_identity_user_id"
)

var awsFuncs = []string{
	funcGetAWSAccountID,
	funcGetAWSAccountAlias,
	funcGetAWSCallerIdentityArn,
	funcGetAWSCallerIdentityUserID,
}

// reasonNoAWSCall is why the AWS identity is not known in the sweep.
const reasonNoAWSCall = "Terramate does not call AWS for values that no fact needs"

// awsTimeout bounds a call to AWS, with the lookup of the credentials, so
// that a missing network does not stop Terramate.
const awsTimeout = 30 * time.Second

// awsDefaultRegion is the region that Terragrunt calls AWS in if the
// environment sets none.
const awsDefaultRegion = "us-east-1"

// The calls to AWS that the functions make.
const (
	awsCallIdentity = "sts:GetCallerIdentity"
	awsCallAlias    = "iam:ListAccountAliases"
)

// awsCallOf returns the call to AWS that the function makes.
func awsCallOf(name string) string {
	if name == funcGetAWSAccountAlias {
		return awsCallAlias
	}
	return awsCallIdentity
}

// awsFunc returns the function of Terragrunt with the given name that returns
// the AWS identity. Like run_cmd, it only calls AWS for a value that a fact
// needs: in the sweep, the identity is the one that the facts got, or else
// it is not known. A failed call fails the function, as in Terragrunt.
func (s *scope) awsFunc(name string) function.Function {
	return function.New(&function.Spec{
		Type: function.StaticReturnType(cty.String),
		Impl: func([]cty.Value, cty.Type) (cty.Value, error) {
			val, reasons, err := s.awsValue(name)
			switch {
			case err != nil:
				return cty.UnknownVal(cty.String), err
			case len(reasons) > 0:
				for _, reason := range reasons {
					s.run.reason("%s", reason)
				}
				return cty.UnknownVal(cty.String), nil
			}
			return cty.StringVal(val), nil
		},
	})
}

// awsValue returns what the function name returns. If the value is not
// known, the reasons tell why.
func (s *scope) awsValue(name string) (string, []string, error) {
	r := s.run
	skipCalls := r.sweeping && !r.sweepCommands
	if skipCalls && len(r.awsResults) == 0 {
		return "", []string{reasonNoAWSCall}, nil
	}
	role, reasons, err := s.iamRole()
	if err != nil || len(reasons) > 0 {
		return "", reasons, err
	}
	call := awsCallOf(name)
	key := call + "\x01" + role.key()
	if skipCalls {
		res, ok := r.awsResults[key]
		if !ok {
			return "", []string{reasonNoAWSCall}, nil
		}
		return res.value(name)
	}
	settings, reason := r.awsSettings()
	if reason != "" {
		return "", []string{reason}, nil
	}
	settings.role = role
	if s.loadingIncludes {
		s.awsInIncludes = true
	}
	res := r.x.aws.call(call, settings)
	r.awsResults[key] = res
	return res.value(name)
}

// awsResult is the result of a call to AWS.
type awsResult struct {
	account string
	arn     string
	userID  string
	alias   string
	err     error
}

// value returns what the function name returns for the result.
func (res awsResult) value(name string) (string, []string, error) {
	if res.err != nil {
		return "", nil, errors.E(res.err, "calling AWS for %s", name)
	}
	switch name {
	case funcGetAWSAccountID:
		return res.account, nil, nil
	case funcGetAWSCallerIdentityArn:
		return res.arn, nil, nil
	case funcGetAWSCallerIdentityUserID:
		return res.userID, nil, nil
	}
	return res.alias, nil, nil
}

// awsSettings are what a call to AWS takes from the environment of
// Terragrunt where it differs from the environment of the process. The AWS
// SDK takes everything else from the environment of the process.
type awsSettings struct {
	region string

	// The credentials of the environment, if it changes them.
	accessKeyID     string
	secretAccessKey string
	sessionToken    string

	// The profile, if the environment changes it.
	profile string

	// The shared configuration files, if the environment changes them.
	configFile      string
	credentialsFile string

	// The instance metadata service, if the environment changes it.
	imdsState    imds.ClientEnableState
	imdsEndpoint string

	// The endpoints of the services, if the environment changes them.
	stsEndpoint string
	iamEndpoint string

	// role is the IAM role to assume for the call, if there is one.
	role iamRole
}

// key returns the key that the result of a call with the settings is kept
// by.
func (set awsSettings) key() string {
	return strings.Join([]string{
		set.region, set.accessKeyID, set.secretAccessKey, set.sessionToken, set.profile,
		set.configFile, set.credentialsFile, strconv.Itoa(int(set.imdsState)), set.imdsEndpoint,
		set.stsEndpoint, set.iamEndpoint, set.role.key(),
	}, "\x00")
}

// awsUnpassedVars are the variables that the AWS SDK takes from the
// environment of the process and that Terramate cannot pass to it.
var awsUnpassedVars = []string{
	"AWS_WEB_IDENTITY_TOKEN_FILE",
	"AWS_ROLE_ARN",
	"AWS_ROLE_SESSION_NAME",
	"AWS_CONTAINER_CREDENTIALS_FULL_URI",
	"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
	"AWS_CONTAINER_AUTHORIZATION_TOKEN",
	"AWS_CA_BUNDLE",
	"AWS_USE_FIPS_ENDPOINT",
	"AWS_USE_DUALSTACK_ENDPOINT",
	"AWS_EC2_METADATA_SERVICE_ENDPOINT_MODE",
	"AWS_EC2_METADATA_V1_DISABLED",
}

// awsSettings returns the settings that a call to AWS takes from the
// environment of Terragrunt. The AWS SDK reads the environment of the
// process, so a variable that the environment of Terragrunt changes is
// passed to the SDK. If one cannot be passed, the reason tells which, and
// the identity is not known. The variables are recorded as looked up.
func (r *run) awsSettings() (awsSettings, string) {
	// get returns the value of the variable for Terragrunt and tells if it
	// differs from the one of the process.
	get := func(name string) (string, bool) {
		val, ok := r.lookupEnv(name)
		procVal, procOK := os.LookupEnv(name)
		return val, val != procVal || ok != procOK
	}
	// first returns the first value of the variables that is not empty,
	// for Terragrunt and for the process, as the AWS SDK takes them, and
	// tells if they differ.
	first := func(names ...string) (string, string, bool) {
		var val, procVal string
		changed := false
		for _, name := range names {
			v, c := get(name)
			changed = changed || c
			if val == "" {
				val = v
			}
			if p := os.Getenv(name); procVal == "" {
				procVal = p
			}
		}
		return val, procVal, changed
	}
	cannot := func(name string) string {
		return "Terramate cannot call AWS with the variable " + name + " of the environment of Terragrunt"
	}

	var set awsSettings
	// Terragrunt calls AWS in the region of the environment.
	set.region, _, _ = first("AWS_REGION", "AWS_DEFAULT_REGION")
	if set.region == "" {
		set.region = awsDefaultRegion
	}

	keyID, procKeyID, keyChanged := first("AWS_ACCESS_KEY_ID", "AWS_ACCESS_KEY")
	secret, procSecret, secretChanged := first("AWS_SECRET_ACCESS_KEY", "AWS_SECRET_KEY")
	token, tokenChanged := get("AWS_SESSION_TOKEN")
	if keyChanged || secretChanged || tokenChanged {
		switch {
		case keyID != "" && secret != "":
			set.accessKeyID, set.secretAccessKey, set.sessionToken = keyID, secret, token
		case procKeyID != "" && procSecret != "":
			return set, cannot("AWS_ACCESS_KEY_ID")
		}
	}

	if profile, procProfile, changed := first("AWS_PROFILE", "AWS_DEFAULT_PROFILE"); changed {
		switch {
		case profile != "":
			set.profile = profile
		case procProfile != "":
			return set, cannot("AWS_PROFILE")
		}
	}

	homeVar := "HOME"
	if runtime.GOOS == "windows" {
		homeVar = "USERPROFILE"
	}
	home, homeChanged := get(homeVar)
	configFile, configChanged := get("AWS_CONFIG_FILE")
	credentialsFile, credentialsChanged := get("AWS_SHARED_CREDENTIALS_FILE")
	if homeChanged || configChanged || credentialsChanged {
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if configFile == "" {
			configFile = filepath.Join(home, ".aws", "config")
		}
		if credentialsFile == "" {
			credentialsFile = filepath.Join(home, ".aws", "credentials")
		}
		set.configFile, set.credentialsFile = configFile, credentialsFile
	}

	if disabled, changed := get("AWS_EC2_METADATA_DISABLED"); changed {
		set.imdsState = imds.ClientEnabled
		if strings.EqualFold(disabled, "true") {
			set.imdsState = imds.ClientDisabled
		}
	}
	if endpoint, changed := get("AWS_EC2_METADATA_SERVICE_ENDPOINT"); changed {
		if endpoint == "" {
			return set, cannot("AWS_EC2_METADATA_SERVICE_ENDPOINT")
		}
		set.imdsEndpoint = endpoint
	}

	ignore, ignoreChanged := get("AWS_IGNORE_CONFIGURED_ENDPOINT_URLS")
	general, generalChanged := get("AWS_ENDPOINT_URL")
	for _, svc := range []struct {
		name     string
		endpoint *string
	}{
		{"STS", &set.stsEndpoint},
		{"IAM", &set.iamEndpoint},
	} {
		name := "AWS_ENDPOINT_URL_" + svc.name
		endpoint, changed := get(name)
		if !changed && !generalChanged && !ignoreChanged {
			continue
		}
		procEndpoint := cmpOr(os.Getenv(name), os.Getenv("AWS_ENDPOINT_URL"))
		if strings.EqualFold(os.Getenv("AWS_IGNORE_CONFIGURED_ENDPOINT_URLS"), "true") {
			procEndpoint = ""
		}
		endpoint = cmpOr(endpoint, general)
		if strings.EqualFold(ignore, "true") {
			endpoint = ""
		}
		if endpoint == "" && procEndpoint != "" {
			return set, cannot(name)
		}
		*svc.endpoint = endpoint
	}

	for _, name := range awsUnpassedVars {
		if _, changed := get(name); changed {
			return set, cannot(name)
		}
	}
	return set, ""
}

func cmpOr(vals ...string) string {
	for _, val := range vals {
		if val != "" {
			return val
		}
	}
	return ""
}

// awsCache makes the calls to AWS and keeps their results, once for each
// call and each environment, since the identity does not change while
// Terramate runs. The calls in one environment share the credentials of an
// IAM role, so that it is assumed once.
type awsCache struct {
	mu      sync.Mutex
	entries map[string]*awsEntry
	roles   map[string]*aws.CredentialsCache
}

// awsEntry is the result of a call to AWS.
type awsEntry struct {
	once sync.Once
	res  awsResult
}

// call makes the call to AWS with the settings, once.
func (c *awsCache) call(call string, set awsSettings) awsResult {
	key := call + "\x01" + set.key()
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]*awsEntry{}
	}
	entry, ok := c.entries[key]
	if !ok {
		entry = &awsEntry{}
		c.entries[key] = entry
	}
	c.mu.Unlock()

	entry.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), awsTimeout)
		defer cancel()
		entry.res = callAWS(ctx, call, set, c.roleCredentials)
	})
	return entry.res
}

// roleCredentials returns the credentials of the role of the settings, which
// newProvider assumes. The calls with the same settings share them.
func (c *awsCache) roleCredentials(set awsSettings, newProvider func() aws.CredentialsProvider) *aws.CredentialsCache {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.roles == nil {
		c.roles = map[string]*aws.CredentialsCache{}
	}
	key := set.key()
	creds, ok := c.roles[key]
	if !ok {
		creds = aws.NewCredentialsCache(newProvider())
		c.roles[key] = creds
	}
	return creds
}

// callAWS makes the call to AWS with the credentials that the AWS SDK finds
// in the environment, or with the ones of the role that it assumes with them,
// as Terragrunt does.
func callAWS(ctx context.Context, call string, set awsSettings,
	roleCredentials func(awsSettings, func() aws.CredentialsProvider) *aws.CredentialsCache,
) awsResult {
	opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(set.region)}
	if set.accessKeyID != "" {
		opts = append(opts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(set.accessKeyID, set.secretAccessKey, set.sessionToken)))
	}
	if set.profile != "" {
		opts = append(opts, awsconfig.WithSharedConfigProfile(set.profile))
	}
	if set.configFile != "" {
		opts = append(opts,
			awsconfig.WithSharedConfigFiles([]string{set.configFile}),
			awsconfig.WithSharedCredentialsFiles([]string{set.credentialsFile}))
	}
	if set.imdsState != imds.ClientDefaultEnableState {
		opts = append(opts, awsconfig.WithEC2IMDSClientEnableState(set.imdsState))
	}
	if set.imdsEndpoint != "" {
		opts = append(opts, awsconfig.WithEC2IMDSEndpoint(set.imdsEndpoint))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return awsResult{err: errors.E(err, "loading the AWS configuration")}
	}

	newSTS := func() *sts.Client {
		return sts.NewFromConfig(cfg, func(o *sts.Options) {
			if set.stsEndpoint != "" {
				o.BaseEndpoint = aws.String(set.stsEndpoint)
			}
		})
	}
	if role := set.role; role.arn != "" {
		cfg.Credentials = roleCredentials(set, func() aws.CredentialsProvider {
			// Terragrunt names a session by the time.
			session := cmpOr(role.session, strconv.FormatInt(time.Now().UTC().UnixNano(), 10))
			if role.token != "" || role.tokenFile != "" {
				return stscreds.NewWebIdentityRoleProvider(newSTS(), role.arn, roleToken(role),
					func(o *stscreds.WebIdentityRoleOptions) {
						o.RoleSessionName = session
						o.Duration = role.duration
					})
			}
			return stscreds.NewAssumeRoleProvider(newSTS(), role.arn,
				func(o *stscreds.AssumeRoleOptions) {
					o.RoleSessionName = session
					o.Duration = role.duration
				})
		})
	}

	if call == awsCallAlias {
		client := iam.NewFromConfig(cfg, func(o *iam.Options) {
			if set.iamEndpoint != "" {
				o.BaseEndpoint = aws.String(set.iamEndpoint)
			}
		})
		out, err := client.ListAccountAliases(ctx, &iam.ListAccountAliasesInput{})
		if err != nil {
			return awsResult{err: err}
		}
		// An account has one alias at most.
		if len(out.AccountAliases) == 0 {
			return awsResult{}
		}
		return awsResult{alias: out.AccountAliases[0]}
	}

	out, err := newSTS().GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return awsResult{err: err}
	}
	return awsResult{
		account: aws.ToString(out.Account),
		arn:     aws.ToString(out.Arn),
		userID:  aws.ToString(out.UserId),
	}
}
