package cas

import (
	"errors"
	"fmt"
	"testing"

	"github.com/owncloud/reva/v2/pkg/errtypes"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestIsConflict(t *testing.T) {
	tests := map[string]struct {
		err  error
		want bool
	}{
		"aborted":             {errtypes.Aborted("etag changed"), true},
		"precondition failed": {errtypes.PreconditionFailed("etag changed"), true},
		"already exists":      {errtypes.AlreadyExists("file created concurrently"), true},
		"too early":           {errtypes.TooEarly("upload in progress"), true},
		"not found":           {errtypes.NotFound("nope"), false},
		"not modified":        {errtypes.NotModified("nope"), false},
		"generic error":       {errors.New("boom"), false},
		"nil error":           {nil, false},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := IsConflict(tc.err); got != tc.want {
				t.Errorf("IsConflict(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestIsSyncTransient(t *testing.T) {
	tests := map[string]struct {
		err  error
		want bool
	}{
		"too early":        {errtypes.TooEarly("upload in progress"), true},
		"grpc unavailable": {status.Error(grpccodes.Unavailable, "down"), true},
		"not found":        {errtypes.NotFound("nope"), false},
		"generic error":    {errors.New("boom"), false},
		"nil error":        {nil, false},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := IsSyncTransient(tc.err); got != tc.want {
				t.Errorf("IsSyncTransient(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestIsTransientGRPCStatus(t *testing.T) {
	tests := map[string]struct {
		err  error
		want bool
	}{
		"unavailable":        {status.Error(grpccodes.Unavailable, "down"), true},
		"deadline exceeded":  {status.Error(grpccodes.DeadlineExceeded, "slow"), true},
		"canceled":           {status.Error(grpccodes.Canceled, "canceled"), true},
		"resource exhausted": {status.Error(grpccodes.ResourceExhausted, "busy"), true},
		"not a grpc status":  {errors.New("boom"), false},
		"other grpc code":    {status.Error(grpccodes.NotFound, "nope"), false},
		"wrapped grpc error": {fmt.Errorf("download: %w", status.Error(grpccodes.Unavailable, "down")), true},
		"nil error":          {nil, false},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := IsTransientGRPCStatus(tc.err); got != tc.want {
				t.Errorf("IsTransientGRPCStatus(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// Each download that gets a 304 checks its NotModified error. The check of an
// error that is not a gRPC error must not build a gRPC status from the text
// of the error.
func TestIsSyncTransientOfAnErrorThatIsNotAGRPCErrorDoesNotAllocate(t *testing.T) {
	for name, err := range map[string]error{
		"not modified": errtypes.NotModified("etag matches"),
		"not found":    errtypes.NotFound("nope"),
	} {
		t.Run(name, func(t *testing.T) {
			allocs := testing.AllocsPerRun(100, func() { _ = IsSyncTransient(err) })
			if allocs != 0 {
				t.Errorf("IsSyncTransient(%v) makes %v allocations, want 0", err, allocs)
			}
		})
	}
}
