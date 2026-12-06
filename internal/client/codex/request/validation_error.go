package codexrequest

import "errors"

// IsLocalValidationError identifies errors that were deliberately classified at
// a local Codex input or ownership boundary, rather than rejected by upstream.
// Preserve the marker through wrappers; HTTP status and message alone are not
// sufficient to exempt an error from an operator's upstream handling policy.
func IsLocalValidationError(err error) bool {
	var local interface{ IsLocalRequestValidation() bool }
	return errors.As(err, &local) && local.IsLocalRequestValidation()
}
