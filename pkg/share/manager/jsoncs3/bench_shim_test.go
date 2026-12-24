package jsoncs3_test

// This file is the only part of the benchmarks that depends on the
// constructor and on the fields of jsoncs3.Manager. When a commit changes
// them, change only this file. The scenarios in bench_test.go then stay the
// same for the old commit and for the new commit.

import (
	"context"
	"time"

	"github.com/owncloud/reva/v2/pkg/events"
	"github.com/owncloud/reva/v2/pkg/share/manager/jsoncs3"
	"github.com/owncloud/reva/v2/pkg/storage/utils/metadata"
)

// newBenchManager returns a new manager with an empty cache. A manager is one
// pod.
func newBenchManager(s metadata.Storage, es events.Stream, maxConcurrency int) (*jsoncs3.Manager, error) {
	return jsoncs3.New(s, nil, 0, es, maxConcurrency)
}

// closeBenchManager stops the background work of a manager. Without it, the
// cleanup loop of each manager runs until the end of the process. It then
// does work and allocates memory in the later benchmarks.
func closeBenchManager(m *jsoncs3.Manager) { m.Close() }

// runBackgroundCleanup runs one time the cleanup that the manager otherwise
// does in its background loop. The loop waits one CleanupInterval, so it does
// not run inside the measured time. The scenarios call this function after a
// listing, so that the counts include the cleanup work.
//
// On a commit where the listing does the cleanup itself, this function must
// do nothing.
func runBackgroundCleanup(m *jsoncs3.Manager) { m.CleanupSuspects(context.Background()) }

// setStaleGracePeriod sets the time that a pod waits before it removes a
// stale share. 0 removes it at once.
func setStaleGracePeriod(m *jsoncs3.Manager, d time.Duration) {
	m.StaleShareGracePeriod = d
}
