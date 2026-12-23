package tokencache

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeClock is a clock that moves only when the test moves it.
type fakeClock struct{ now atomic.Int64 }

func newFakeClock() *fakeClock {
	c := &fakeClock{}
	c.now.Store(time.Now().UnixNano())
	return c
}

func (c *fakeClock) Now() time.Time          { return time.Unix(0, c.now.Load()) }
func (c *fakeClock) advance(d time.Duration) { c.now.Add(int64(d)) }

// signToken returns a JWT with the given id that starts at the clock and
// lasts for lifetime.
func signToken(t testing.TB, clock *fakeClock, id int, lifetime time.Duration) string {
	t.Helper()
	claims := jwt.MapClaims{
		"id":  strconv.Itoa(id),
		"iat": clock.Now().Unix(),
		"exp": clock.Now().Add(lifetime).Unix(),
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("k"))
	require.NoError(t, err)
	return s
}

// counter returns a fetch function that mints a new token on each call, and
// the number of calls.
func counter(t testing.TB, clock *fakeClock, lifetime time.Duration) (func() (string, error), *atomic.Int32) {
	var calls atomic.Int32
	return func() (string, error) {
		n := int(calls.Add(1))
		return signToken(t, clock, n, lifetime), nil
	}, &calls
}

func TestFetchReusesTheToken(t *testing.T) {
	clock := newFakeClock()
	c := &Cache{Now: clock.Now}
	fetch, calls := counter(t, clock, time.Hour)

	first, err := c.Fetch(context.Background(), fetch)
	require.NoError(t, err)
	second, err := c.Fetch(context.Background(), fetch)
	require.NoError(t, err)

	assert.Equal(t, first, second)
	assert.EqualValues(t, 1, calls.Load())
}

func TestTokenWithoutExpiryIsNotCached(t *testing.T) {
	c := &Cache{}
	var calls atomic.Int32
	fetch := func() (string, error) {
		calls.Add(1)
		return "not-a-jwt", nil
	}

	for i := 0; i < 3; i++ {
		tkn, err := c.Fetch(context.Background(), fetch)
		require.NoError(t, err)
		assert.Equal(t, "not-a-jwt", tkn)
	}
	assert.EqualValues(t, 3, calls.Load())
}

func TestTokenIsRefreshedAtEightyPercentOfItsLifetime(t *testing.T) {
	clock := newFakeClock()
	c := &Cache{Now: clock.Now}
	fetch, calls := counter(t, clock, 100*time.Minute)

	first, err := c.Fetch(context.Background(), fetch)
	require.NoError(t, err)

	clock.advance(79 * time.Minute)
	tkn, err := c.Fetch(context.Background(), fetch)
	require.NoError(t, err)
	assert.Equal(t, first, tkn, "the token is still in the first 80 % of its lifetime")

	clock.advance(time.Minute)
	tkn, err = c.Fetch(context.Background(), fetch)
	require.NoError(t, err)
	assert.NotEqual(t, first, tkn, "the token is at 80 % of its lifetime")
	assert.EqualValues(t, 2, calls.Load())
}

func TestMaxAgeLimitsTheTimeInTheCache(t *testing.T) {
	clock := newFakeClock()
	c := &Cache{Now: clock.Now, MaxAge: 5 * time.Minute}
	fetch, calls := counter(t, clock, 24*time.Hour)

	first, err := c.Fetch(context.Background(), fetch)
	require.NoError(t, err)

	clock.advance(4 * time.Minute)
	tkn, err := c.Fetch(context.Background(), fetch)
	require.NoError(t, err)
	assert.Equal(t, first, tkn)

	clock.advance(time.Minute)
	tkn, err = c.Fetch(context.Background(), fetch)
	require.NoError(t, err)
	assert.NotEqual(t, first, tkn, "the token is in the cache for MaxAge")
	assert.EqualValues(t, 2, calls.Load())
}

func TestInvalidateRemovesTheToken(t *testing.T) {
	clock := newFakeClock()
	c := &Cache{Now: clock.Now}
	fetch, calls := counter(t, clock, time.Hour)

	first, err := c.Fetch(context.Background(), fetch)
	require.NoError(t, err)
	c.Invalidate(first)
	second, err := c.Fetch(context.Background(), fetch)
	require.NoError(t, err)

	assert.NotEqual(t, first, second)
	assert.EqualValues(t, 2, calls.Load())
}

func TestInvalidateKeepsANewerToken(t *testing.T) {
	clock := newFakeClock()
	c := &Cache{Now: clock.Now}
	fetch, calls := counter(t, clock, time.Hour)

	old, err := c.Fetch(context.Background(), fetch)
	require.NoError(t, err)
	c.Invalidate(old)
	newer, err := c.Fetch(context.Background(), fetch)
	require.NoError(t, err)

	// A second caller that still has the old token invalidates it late.
	c.Invalidate(old)
	tkn, err := c.Fetch(context.Background(), fetch)
	require.NoError(t, err)

	assert.Equal(t, newer, tkn)
	assert.EqualValues(t, 2, calls.Load())
}

func TestAnErrorIsNotCached(t *testing.T) {
	c := &Cache{}
	var calls atomic.Int32
	boom := errors.New("boom")
	fetch := func() (string, error) {
		calls.Add(1)
		return "", boom
	}

	_, err := c.Fetch(context.Background(), fetch)
	require.ErrorIs(t, err, boom)
	_, err = c.Fetch(context.Background(), fetch)
	require.ErrorIs(t, err, boom)
	assert.EqualValues(t, 2, calls.Load())
}

func TestParallelCallersShareOneFetch(t *testing.T) {
	clock := newFakeClock()
	c := &Cache{Now: clock.Now}
	release := make(chan struct{})
	var calls atomic.Int32
	fetch := func() (string, error) {
		calls.Add(1)
		<-release
		return signToken(t, clock, 1, time.Hour), nil
	}

	const callers = 20
	tokens := make([]string, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tkn, err := c.Fetch(context.Background(), fetch)
			assert.NoError(t, err)
			tokens[i] = tkn
		}(i)
	}
	// Give the callers time to join the shared fetch.
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()

	assert.EqualValues(t, 1, calls.Load())
	for _, tkn := range tokens {
		assert.Equal(t, tokens[0], tkn)
	}
}

func TestACanceledCallerStopsWaiting(t *testing.T) {
	clock := newFakeClock()
	c := &Cache{Now: clock.Now}
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	fetch := func() (string, error) {
		close(started)
		<-release
		return signToken(t, clock, 1, time.Hour), nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.Fetch(ctx, fetch)
		done <- err
	}()
	<-started
	cancel()

	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("the canceled caller still waits for the shared fetch")
	}
}
