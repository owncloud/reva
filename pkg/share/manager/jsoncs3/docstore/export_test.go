package docstore

import (
	"context"
	"time"
)

// SetWait replaces the backoff wait for a test. It returns a function that
// sets the old wait back.
func SetWait(f func(ctx context.Context, d time.Duration) error) (restore func()) {
	old := wait
	wait = f
	return func() { wait = old }
}
