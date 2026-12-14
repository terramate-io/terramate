// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// funcGetDefaultRetryableErrors is the function of Terragrunt that returns
// the errors that it retries by default.
const funcGetDefaultRetryableErrors = "get_default_retryable_errors"

// defaultRetryableErrors are the errors that get_default_retryable_errors
// returns, as in Terragrunt 1.0.1 and later.
var defaultRetryableErrors = []string{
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
	`(?s).*could not query provider registry.*context deadline exceeded.*`,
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
}

// defaultRetryableErrorsFunc returns the function get_default_retryable_errors.
func defaultRetryableErrorsFunc() function.Function {
	return function.New(&function.Spec{
		Type: function.StaticReturnType(cty.List(cty.String)),
		Impl: func([]cty.Value, cty.Type) (cty.Value, error) {
			vals := make([]cty.Value, len(defaultRetryableErrors))
			for i, e := range defaultRetryableErrors {
				vals[i] = cty.StringVal(e)
			}
			return cty.ListVal(vals), nil
		},
	})
}
