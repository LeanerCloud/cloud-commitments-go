package gcp

import (
	"errors"
	"fmt"
	"testing"

	"google.golang.org/api/googleapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func forbidden403() *googleapi.Error {
	return &googleapi.Error{Code: 403, Message: "forbidden", Errors: []googleapi.ErrorItem{{Reason: "forbidden"}}}
}

func TestIsPermissionError_403ByReason(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]bool{
		"forbidden": true, "insufficientPermissions": true,
		"rateLimitExceeded": false, "quotaExceeded": false, "accessNotConfigured": false, "": false,
	} {
		err := &googleapi.Error{Code: 403, Errors: []googleapi.ErrorItem{{Reason: reason}}}
		if got := IsPermissionError(err); got != want {
			t.Errorf("reason %q: got %v, want %v", reason, got, want)
		}
	}
}

func TestIsPermissionError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
		{
			name: "googleapi 403 direct",
			err:  forbidden403(),
			want: true,
		},
		{
			name: "googleapi 403 wrapped via fmt.Errorf",
			err: fmt.Errorf("failed to list regions: %w",
				forbidden403()),
			want: true,
		},
		{
			name: "googleapi 404 not a permission error",
			err:  &googleapi.Error{Code: 404, Message: "not found"},
			want: false,
		},
		{
			name: "googleapi 500 not a permission error",
			err:  &googleapi.Error{Code: 500, Message: "internal"},
			want: false,
		},
		{
			name: "grpc PermissionDenied direct",
			err:  status.Error(codes.PermissionDenied, "missing role"),
			want: true,
		},
		{
			name: "grpc PermissionDenied wrapped via fmt.Errorf",
			err: fmt.Errorf("get recommendations: %w",
				status.Error(codes.PermissionDenied, "missing role")),
			want: true,
		},
		{
			name: "grpc NotFound not a permission error",
			err:  status.Error(codes.NotFound, "no such project"),
			want: false,
		},
		{
			name: "grpc Unavailable not a permission error",
			err:  status.Error(codes.Unavailable, "transient"),
			want: false,
		},
		{
			name: "generic error",
			err:  errors.New("network is unreachable"),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := IsPermissionError(tt.err)
			if got != tt.want {
				t.Errorf("IsPermissionError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
