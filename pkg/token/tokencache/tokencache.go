// Package tokencache keeps one access token until it is close to its end.
//
// The cache reads the lifetime of a token from its JWT claims. It does not
// verify the signature: the cache only needs the lifetime, and the services
// verify the token on each call. The cache does not keep a token without a
// usable expiry.
package tokencache

import (
	"context"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/sync/singleflight"
)

// RefreshFraction is the part of the lifetime of a token after which the
// cache gets a new token. The cache never gives out a token that is close to
// its end.
const RefreshFraction = 0.8

// Cache holds one token. The zero value is ready to use.
type Cache struct {
	// MaxAge limits the time that the cache keeps a token. Zero means that
	// only the lifetime of the token sets the limit.
	MaxAge time.Duration
	// Now is the clock of the cache. Nil means time.Now.
	Now func() time.Time

	mu        sync.Mutex
	token     string
	refreshAt time.Time

	// group lets parallel callers share one fetch.
	group singleflight.Group
}

func (c *Cache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Get returns the token when it is still valid.
func (c *Cache) Get() (string, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == "" || !now.Before(c.refreshAt) {
		return "", false
	}
	return c.token, true
}

// Invalidate removes token from the cache. It keeps a newer token that
// another caller stored in the meantime.
func (c *Cache) Invalidate(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == token {
		c.token, c.refreshAt = "", time.Time{}
	}
}

// Fetch returns the cached token. When there is no valid token, it calls
// fetch and stores the result. Parallel callers share one call of fetch. A
// caller stops to wait when ctx ends, and the shared call continues for the
// other callers. fetch must set a limit on its own duration, because the
// cancel of one caller does not stop it.
func (c *Cache) Fetch(ctx context.Context, fetch func() (string, error)) (string, error) {
	if token, ok := c.Get(); ok {
		return token, nil
	}
	ch := c.group.DoChan("fetch", func() (any, error) {
		if token, ok := c.Get(); ok {
			return token, nil
		}
		token, err := fetch()
		if err != nil {
			return "", err
		}
		c.store(token)
		return token, nil
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		return res.Val.(string), nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// store keeps token when it has a usable expiry.
func (c *Cache) store(token string) {
	now := c.now()
	refreshAt, ok := RefreshTime(token, now)
	if !ok {
		return
	}
	if c.MaxAge > 0 && now.Add(c.MaxAge).Before(refreshAt) {
		refreshAt = now.Add(c.MaxAge)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token, c.refreshAt = token, refreshAt
}

// RefreshTime returns the time at which the token must be replaced. It
// returns false when the token has no usable expiry.
func RefreshTime(token string, now time.Time) (time.Time, bool) {
	var claims jwt.RegisteredClaims
	if _, _, err := jwt.NewParser().ParseUnverified(token, &claims); err != nil || claims.ExpiresAt == nil {
		return time.Time{}, false
	}
	start := now
	if claims.IssuedAt != nil && claims.IssuedAt.Before(now) {
		start = claims.IssuedAt.Time
	}
	lifetime := claims.ExpiresAt.Sub(start)
	if lifetime <= 0 {
		return time.Time{}, false
	}
	refreshAt := start.Add(time.Duration(float64(lifetime) * RefreshFraction))
	if !refreshAt.After(now) {
		return time.Time{}, false
	}
	return refreshAt, true
}
