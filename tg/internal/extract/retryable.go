// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"slices"

	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// funcGetDefaultRetryableErrors is the function of Terragrunt that returns
// the errors that it retries by default.
const funcGetDefaultRetryableErrors = "get_default_retryable_errors"

// retryableErrors082 are the errors that get_default_retryable_errors returns
// in Terragrunt before 0.99.0, as in 0.82.0.
var retryableErrors082 = []string{
	`(?s).*Failed to load state.*tcp.*timeout.*`,
	`(?s).*Failed to load backend.*TLS handshake timeout.*`,
	`(?s).*Creating metric alarm failed.*request to update this alarm is in progress.*`,
	`(?s).*Error installing provider.*TLS handshake timeout.*`,
	`(?s).*Error configuring the backend.*TLS handshake timeout.*`,
	`(?s).*Error installing provider.*tcp.*timeout.*`,
	`(?s).*Error installing provider.*tcp.*connection reset by peer.*`,
	`NoSuchBucket: The specified bucket does not exist`,
	`(?s).*Error creating SSM parameter: TooManyUpdates:.*`,
	`(?s).*app.terraform.io.*: 429 Too Many Requests.*`,
	`(?s).*ssh_exchange_identification.*Connection closed by remote host.*`,
	`(?s).*Client\.Timeout exceeded while awaiting headers.*`,
	`(?s).*Could not download module.*The requested URL returned error: 429.*`,
	`(?s).*net/http: TLS.*handshake timeout.*`,
}

// retryableErrors099 are the errors of Terragrunt 0.99.0 to 1.0.0.
var retryableErrors099 = slices.Concat(retryableErrors082, []string{
	`(?s).*could not query provider registry.*context deadline exceeded.*`,
})

// retryableErrors101 are the errors of Terragrunt 1.0.1 and later.
var retryableErrors101 = slices.Concat(retryableErrors099, []string{
	`(?s).*provider.*TLS handshake timeout.*`,
	`(?s).*provider.*tcp.*timeout.*`,
	`(?s).*provider.*tcp.*connection reset by peer.*`,
	`(?s).*provider.*context deadline exceeded.*`,
	`(?s).*registry.*context deadline exceeded.*`,
	`(?s).*Failed to resolve provider.*timeout.*`,
	`(?s).*Failed to resolve provider.*connection reset by peer.*`,
	`(?s).*Failed to resolve provider.*context deadline exceeded.*`,
	`(?s).*could not connect to registry.*timeout.*`,
	`(?s).*could not connect to registry.*connection reset by peer.*`,
	`(?s).*could not connect to registry.*context deadline exceeded.*`,
	`(?s).*failed to request discovery document.*context deadline exceeded.*`,
	`(?s).*Failed to query available provider packages.*timeout.*`,
	`(?s).*Failed to query available provider packages.*connection reset by peer.*`,
	`(?s).*Failed to query available provider packages.*context deadline exceeded.*`,
})

// retryableErrorsReason is why Terragrunt versions disagree on a
// configuration that uses the default retryable errors.
const retryableErrorsReason = "Terragrunt versions disagree on this configuration: " +
	"get_default_retryable_errors returns other errors in other versions"

// retryableErrorsSplits are the splits of Terragrunt versions on the errors
// that get_default_retryable_errors returns, with the errors of the older
// versions of each. The later versions of the first split return
// retryableErrors101.
var retryableErrorsSplits = []struct {
	errors []string
	split  versionSplit
}{
	{
		errors: retryableErrors099,
		split: versionSplit{
			reason: retryableErrorsReason,
			later:  "Terragrunt 1.0.1 and later",
			older:  "Terragrunt 0.99.0 to 1.0.0",
		},
	},
	{
		errors: retryableErrors082,
		split: versionSplit{
			reason: retryableErrorsReason,
			later:  "Terragrunt 0.99.0 and later",
			older:  "Terragrunt before 0.99.0",
		},
	},
}

// defaultRetryableErrorsFunc returns the function get_default_retryable_errors,
// which returns the errors of the Terragrunt version that the run evaluates
// the configuration as.
func (s *scope) defaultRetryableErrorsFunc() function.Function {
	return function.New(&function.Spec{
		Type: function.StaticReturnType(cty.List(cty.String)),
		Impl: func([]cty.Value, cty.Type) (cty.Value, error) {
			s.run.usesRetryableErrors = true
			errs := s.run.retryableErrors
			if errs == nil {
				errs = retryableErrors101
			}
			vals := make([]cty.Value, len(errs))
			for i, e := range errs {
				vals[i] = cty.StringVal(e)
			}
			return cty.ListVal(vals), nil
		},
	})
}
