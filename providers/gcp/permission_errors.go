// Package gcp provides helpers for classifying GCP API errors.
package gcp

import (
	"errors"
	"fmt"

	"google.golang.org/api/googleapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// IsPermissionError reports whether err represents a GCP permission /
// authorization failure — typically a missing IAM role on the deploy
// service account. The GCP collector uses this to downgrade per-account
// log severity from ERROR to WARN: the operator can fix the gap by
// granting the missing role, so it is not a genuine collector error and
// should not drown out other signals in the log stream.
//
// It returns true for:
//   - *googleapi.Error with Code == 403 whose reason is "forbidden" or
//     "insufficientPermissions". The Compute API also answers 403 for
//     rateLimitExceeded, quotaExceeded and accessNotConfigured; those are
//     transient or configuration failures, not a missing role.
//   - gRPC status with codes.PermissionDenied (gRPC surface, e.g. when
//     a client uses the gRPC transport rather than REST)
//
// Wrapped errors (via fmt.Errorf("...: %w", err)) are unwrapped so the
// scheduler's wrap-and-rethrow chain still classifies correctly.
//
// Returns false for nil and for any other error.
func IsPermissionError(err error) bool {
	if err == nil {
		return false
	}

	var gerr *googleapi.Error
	if errors.As(err, &gerr) && gerr.Code == 403 {
		return hasPermissionReason(gerr)
	}

	if s, ok := status.FromError(err); ok && s.Code() == codes.PermissionDenied {
		return true
	}

	return false
}

func hasPermissionReason(gerr *googleapi.Error) bool {
	for _, e := range gerr.Errors {
		if e.Reason == "forbidden" || e.Reason == "insufficientPermissions" {
			return true
		}
	}
	return false
}

// PermissionDeniedError reports that the service account lacks the IAM role
// needed to collect for ProjectID. It is returned instead of an empty result
// so callers cannot mistake a lost role for "no savings available".
// It is constructed only for the region-listing step of GetRecommendations.
type PermissionDeniedError struct {
	Err       error
	ProjectID string
}

func (e *PermissionDeniedError) Error() string {
	return fmt.Sprintf("GCP project %s: insufficient permission to list regions (grant roles/compute.viewer): %v", e.ProjectID, e.Err)
}

func (e *PermissionDeniedError) Unwrap() error { return e.Err }
