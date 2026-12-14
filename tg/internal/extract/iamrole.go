// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/terramate/errors"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// The attributes of a configuration that set the IAM role that Terragrunt
// assumes to call AWS. Terragrunt also has attributes for the name and the
// duration of the session, but it takes them only to run the unit, not to
// read the configuration.
const (
	attrIAMRole             = "iam_role"
	attrIAMWebIdentityToken = "iam_web_identity_token"
)

// The environment variables of the --iam-assume-role flags. The deprecated
// name follows the current one.
var (
	envIAMRole         = []string{"TG_IAM_ASSUME_ROLE", "TERRAGRUNT_IAM_ROLE"}
	envIAMRoleSession  = []string{"TG_IAM_ASSUME_ROLE_SESSION_NAME", "TERRAGRUNT_IAM_ASSUME_ROLE_SESSION_NAME"}
	envIAMRoleDuration = []string{"TG_IAM_ASSUME_ROLE_DURATION", "TERRAGRUNT_IAM_ASSUME_ROLE_DURATION"}
	envIAMRoleToken    = []string{
		"TG_IAM_ASSUME_ROLE_WEB_IDENTITY_TOKEN",
		"TERRAGRUNT_IAM_WEB_IDENTITY_TOKEN",
		"TERRAGRUNT_IAM_ASSUME_ROLE_WEB_IDENTITY_TOKEN",
	}
)

// iamRoleDuration is the duration of the session of a role if the
// environment sets none.
const iamRoleDuration = time.Hour

// iamRole is an IAM role that Terragrunt assumes before it calls AWS. It is
// the zero value if Terragrunt assumes none.
type iamRole struct {
	arn string

	// session is the name of the session. If it is empty, the time is,
	// as in Terragrunt.
	session  string
	duration time.Duration

	// token is the web identity token. If it is empty, the role is
	// assumed with the credentials of the environment.
	token string

	// tokenFile is the file that has the web identity token, if the
	// token names one.
	tokenFile string
}

// key returns the key that the result of a call with the role is kept by.
func (role iamRole) key() string {
	return strings.Join([]string{role.arn, role.session, role.duration.String(), role.token, role.tokenFile}, "\x00")
}

// roleToken gives the web identity token of a role to the AWS SDK.
type roleToken iamRole

// GetIdentityToken returns the token.
func (role roleToken) GetIdentityToken() ([]byte, error) {
	if role.tokenFile == "" {
		return []byte(role.token), nil
	}
	return os.ReadFile(role.tokenFile)
}

// evaluatedRole is the role of a scope. If the role or the token is not
// known, the reasons tell why.
type evaluatedRole struct {
	role         iamRole
	reasons      []string
	tokenReasons []string
	err          error
}

// iamRole returns the IAM role that Terragrunt assumes to call AWS for the
// file of the scope. If it is not known, the reasons tell why. It fails if
// Terragrunt fails on the role.
//
// Terragrunt evaluates the role first, without one, and then reads the
// configuration with it. The role is the one of the environment, or else
// the one of the file: it is merged like a value of the configuration, from
// the files that it includes and merges. An included file, an autoinclude
// file and a configuration that is read only have the role that they set
// themselves.
//
// If the environment has an access key, Terragrunt 0.88.0 and later do not
// assume the role to read the configuration, only to run the unit, so that a
// role that it assumed before is not assumed again with its own credentials.
// Terragrunt 0.82.0 assumes it, which is not followed.
func (s *scope) iamRole() (iamRole, []string, error) {
	r := s.run
	keyID, _ := r.lookupEnv("AWS_ACCESS_KEY_ID")
	secret, _ := r.lookupEnv("AWS_SECRET_ACCESS_KEY")
	if keyID != "" && secret != "" {
		return iamRole{}, nil, nil
	}

	role := iamRole{
		arn:      r.firstEnv(envIAMRole...),
		session:  r.firstEnv(envIAMRoleSession...),
		duration: iamRoleDuration,
		token:    r.firstEnv(envIAMRoleToken...),
	}
	if val := r.firstEnv(envIAMRoleDuration...); val != "" {
		seconds, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			return iamRole{}, nil, errors.E(err, "parsing the duration of %s", strings.Join(envIAMRoleDuration, " or "))
		}
		if seconds > 0 {
			role.duration = time.Duration(seconds) * time.Second
		}
	}

	if role.arn == "" {
		set, err := s.configRole()
		switch {
		case err != nil:
			return iamRole{}, nil, err
		case len(set.reasons) > 0:
			return iamRole{}, set.reasons, nil
		}
		role.arn = set.role.arn
		// The token of the environment wins, and without a role there is
		// no token.
		if role.arn != "" && role.token == "" {
			if len(set.tokenReasons) > 0 {
				return iamRole{}, set.tokenReasons, nil
			}
			role.token = set.role.token
		}
	}
	if role.arn == "" {
		return iamRole{}, nil, nil
	}
	if role.token != "" {
		// The token can name a file. Terragrunt runs in the directory of
		// the unit.
		path := role.token
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(r.original), path)
		}
		if fileExists(path) {
			role.token, role.tokenFile = "", path
		}
	}
	return role, nil, nil
}

// configRole returns the role that the configuration of the scope sets, once
// it is evaluated. It fails if Terragrunt fails on it.
func (s *scope) configRole() (*evaluatedRole, error) {
	if s.withoutRole || s.loadingIncludes && s.role == nil {
		return &evaluatedRole{}, nil
	}
	if s.role == nil || !s.loadingIncludes && s.run.stale(append(s.role.reasons, s.role.tokenReasons...)) {
		s.role = s.evalConfigRole()
	}
	return s.role, s.role.err
}

// evalConfigRole evaluates the role that the configuration of the scope
// sets. A value that is null or empty does not override another one. A
// value that is not known only counts if no other one overrides it.
func (s *scope) evalConfigRole() *evaluatedRole {
	set := &evaluatedRole{}
	for _, sc := range s.roleScopes() {
		for _, value := range []struct {
			name    string
			dest    *string
			reasons *[]string
		}{
			{attrIAMRole, &set.role.arn, &set.reasons},
			{attrIAMWebIdentityToken, &set.role.token, &set.tokenReasons},
		} {
			attr, ok := sc.file.body.Attributes[value.name]
			if !ok {
				continue
			}
			val, reasons, err := sc.evalRoleAttr(attr)
			switch {
			case err != nil:
				return &evaluatedRole{err: err}
			case len(reasons) > 0:
				*value.dest, *value.reasons = "", unique(reasons)
			case val != "":
				*value.dest, *value.reasons = val, nil
			}
		}
	}
	return set
}

// checkRole fails if a value of the file that sets the role fails.
// Terragrunt evaluates them to read the configuration, whether or not it
// assumes the role.
func (s *scope) checkRole() error {
	for _, name := range []string{attrIAMRole, attrIAMWebIdentityToken} {
		if attr, ok := s.file.body.Attributes[name]; ok {
			if _, _, err := s.evalRoleAttr(attr); err != nil {
				return err
			}
		}
	}
	return nil
}

// roleScopes returns the scopes of the files whose role the configuration of
// the scope has, in the order in which they are merged. The last role wins.
func (s *scope) roleScopes() []*scope {
	var scopes []*scope
	for _, inc := range s.includes {
		if inc.strategy != strategyNoMerge {
			scopes = append(scopes, inc.scope.roleScopes()...)
		}
	}
	scopes = append(scopes, s)
	if s.autoinclude != nil {
		scopes = append(scopes, s.autoinclude.roleScopes()...)
	}
	return scopes
}

// evalRoleAttr evaluates an attribute that sets the role, without a role. It
// has locals of its own, since the ones of the scope are evaluated with the
// role. The value is empty if it is null.
func (s *scope) evalRoleAttr(attr *hclsyntax.Attribute) (string, []string, error) {
	sc := s.run.newScope(s.file, s.cfgPath)
	sc.withoutRole = true
	sc.includedBy = s.includedBy
	sc.includes = s.includes
	sc.isAutoinclude = s.isAutoinclude

	val, reasons, _, failed := sc.evalFailing(attr.Expr)
	val, _ = val.UnmarkDeep()
	switch {
	case failed && !skippedCall(reasons):
		return "", nil, failedValue(attr, attr.Name, reasons)
	case failed || !val.IsWhollyKnown():
		return "", append([]string{"the value of " + attr.Name + " is not known"}, reasons...), nil
	case val.IsNull():
		return "", nil, nil
	}
	str, err := convert.Convert(val, cty.String)
	if err != nil {
		return "", nil, errors.E(err, attr.Expr.Range(), "%s must be a string", attr.Name)
	}
	return str.AsString(), nil, nil
}
