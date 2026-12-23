package utils

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	gateway "github.com/cs3org/go-cs3apis/cs3/gateway/v1beta1"
	rpc "github.com/cs3org/go-cs3apis/cs3/rpc/v1beta1"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	ctxpkg "github.com/owncloud/reva/v2/pkg/ctx"
)

// tokenGateway is a gateway that mints a new token on each Authenticate call.
type tokenGateway struct {
	gateway.GatewayAPIClient
	t     testing.TB
	calls atomic.Int32
	// mint returns the token of the n-th call (n starts at 1). Nil means a
	// JWT that lasts for one day.
	mint func(n int) string
	// block, when not nil, runs before the response.
	block func(ctx context.Context) error
	// fail makes the n-th call return an error status.
	fail func(n int) bool
}

func (g *tokenGateway) Authenticate(ctx context.Context, _ *gateway.AuthenticateRequest, _ ...grpc.CallOption) (*gateway.AuthenticateResponse, error) {
	n := int(g.calls.Add(1))
	if g.block != nil {
		if err := g.block(ctx); err != nil {
			return nil, err
		}
	}
	if g.fail != nil && g.fail(n) {
		return &gateway.AuthenticateResponse{Status: &rpc.Status{Code: rpc.Code_CODE_PERMISSION_DENIED, Message: "denied"}}, nil
	}
	tkn := ""
	if g.mint != nil {
		tkn = g.mint(n)
	} else {
		tkn = signServiceToken(g.t, n, 24*time.Hour)
	}
	return &gateway.AuthenticateResponse{Status: &rpc.Status{Code: rpc.Code_CODE_OK}, Token: tkn}, nil
}

func signServiceToken(t testing.TB, id int, lifetime time.Duration) string {
	t.Helper()
	now := serviceUserTokenClock()
	claims := jwt.MapClaims{
		"id":  strconv.Itoa(id),
		"iat": now.Unix(),
		"exp": now.Add(lifetime).Unix(),
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("k"))
	require.NoError(t, err)
	return s
}

// serviceUser returns a service user ID that no other test uses. The token
// cache is global, so each test needs its own key.
func serviceUser(t testing.TB) string {
	return "service-user-" + t.Name()
}

func tokenFromOutgoingContext(ctx context.Context) string {
	md, _ := metadata.FromOutgoingContext(ctx)
	if v := md.Get(ctxpkg.TokenHeader); len(v) > 0 {
		return v[len(v)-1]
	}
	return ""
}

func setServiceUserTokenClock(t testing.TB, now func() time.Time) {
	old := serviceUserTokenClock
	serviceUserTokenClock = now
	t.Cleanup(func() { serviceUserTokenClock = old })
}

func setServiceUserAuthTimeout(t testing.TB, d time.Duration) {
	old := serviceUserAuthTimeout
	serviceUserAuthTimeout = d
	t.Cleanup(func() { serviceUserAuthTimeout = old })
}

func TestServiceUserTokenIsReused(t *testing.T) {
	gw := &tokenGateway{t: t}
	id := serviceUser(t)

	first, err := GetServiceUserToken(context.Background(), gw, id, "secret")
	require.NoError(t, err)
	second, err := GetServiceUserToken(context.Background(), gw, id, "secret")
	require.NoError(t, err)

	assert.Equal(t, first, second)
	assert.EqualValues(t, 1, gw.calls.Load())
}

func TestServiceUserContextCarriesTheCachedToken(t *testing.T) {
	gw := &tokenGateway{t: t}
	id := serviceUser(t)

	tkn, err := GetServiceUserToken(context.Background(), gw, id, "secret")
	require.NoError(t, err)
	ctx, err := GetServiceUserContextWithContext(context.Background(), gw, id, "secret")
	require.NoError(t, err)

	assert.Equal(t, tkn, tokenFromOutgoingContext(ctx))
	assert.EqualValues(t, 1, gw.calls.Load())
}

func TestServiceUserTokenCacheIsPerUserAndSecret(t *testing.T) {
	gw := &tokenGateway{t: t}
	id := serviceUser(t)

	a, err := GetServiceUserToken(context.Background(), gw, id, "secret")
	require.NoError(t, err)
	b, err := GetServiceUserToken(context.Background(), gw, id, "other-secret")
	require.NoError(t, err)
	c, err := GetServiceUserToken(context.Background(), gw, id+"-other", "secret")
	require.NoError(t, err)

	assert.NotEqual(t, a, b)
	assert.NotEqual(t, a, c)
	assert.EqualValues(t, 3, gw.calls.Load())
}

func TestServiceUserTokenWithoutExpiryIsNotCached(t *testing.T) {
	gw := &tokenGateway{t: t, mint: func(int) string { return "plain-token" }}
	id := serviceUser(t)

	for i := 0; i < 3; i++ {
		tkn, err := GetServiceUserToken(context.Background(), gw, id, "secret")
		require.NoError(t, err)
		assert.Equal(t, "plain-token", tkn)
	}
	assert.EqualValues(t, 3, gw.calls.Load())
}

func TestServiceUserTokenFailureIsNotCached(t *testing.T) {
	gw := &tokenGateway{t: t, fail: func(n int) bool { return n == 1 }}
	id := serviceUser(t)

	_, err := GetServiceUserToken(context.Background(), gw, id, "secret")
	require.Error(t, err)
	_, err = GetServiceUserToken(context.Background(), gw, id, "secret")
	require.NoError(t, err)
	assert.EqualValues(t, 2, gw.calls.Load())
}

func TestServiceUserTokenIsReplacedAfterTheMaxAge(t *testing.T) {
	now := time.Now()
	setServiceUserTokenClock(t, func() time.Time { return now })
	gw := &tokenGateway{t: t}
	id := serviceUser(t)

	first, err := GetServiceUserToken(context.Background(), gw, id, "secret")
	require.NoError(t, err)

	now = now.Add(serviceUserTokenMaxAge - time.Second)
	tkn, err := GetServiceUserToken(context.Background(), gw, id, "secret")
	require.NoError(t, err)
	assert.Equal(t, first, tkn)

	now = now.Add(time.Second)
	tkn, err = GetServiceUserToken(context.Background(), gw, id, "secret")
	require.NoError(t, err)
	assert.NotEqual(t, first, tkn)
	assert.EqualValues(t, 2, gw.calls.Load())
}

func TestServiceUserTokenCancelOfOneCallerDoesNotFailTheOthers(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	gw := &tokenGateway{t: t, block: func(ctx context.Context) error {
		started <- struct{}{}
		<-release
		return ctx.Err()
	}}
	id := serviceUser(t)

	ctxA, cancelA := context.WithCancel(context.Background())
	errA := make(chan error, 1)
	go func() {
		_, err := GetServiceUserToken(ctxA, gw, id, "secret")
		errA <- err
	}()
	<-started

	resB := make(chan error, 1)
	go func() {
		_, err := GetServiceUserToken(context.Background(), gw, id, "secret")
		resB <- err
	}()
	// Give caller B time to join the shared call.
	time.Sleep(50 * time.Millisecond)

	cancelA()
	select {
	case err := <-errA:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("the canceled caller still waits")
	}

	close(release)
	select {
	case err := <-resB:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("caller B never got a token")
	}
	assert.EqualValues(t, 1, gw.calls.Load())
}

func TestServiceUserAuthenticateIsBounded(t *testing.T) {
	setServiceUserAuthTimeout(t, 100*time.Millisecond)
	gw := &tokenGateway{t: t, block: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	id := serviceUser(t)

	done := make(chan error, 1)
	go func() {
		_, err := GetServiceUserToken(context.Background(), gw, id, "secret")
		done <- err
	}()
	select {
	case err := <-done:
		assert.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Authenticate has no time limit")
	}
}
