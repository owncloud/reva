package metadata

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	gateway "github.com/cs3org/go-cs3apis/cs3/gateway/v1beta1"
	rpc "github.com/cs3org/go-cs3apis/cs3/rpc/v1beta1"
	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	grpcmetadata "google.golang.org/grpc/metadata"

	"github.com/owncloud/reva/v2/pkg/autoprop"
	ctxpkg "github.com/owncloud/reva/v2/pkg/ctx"
	"github.com/owncloud/reva/v2/pkg/rgrpc/todo/pool"
)

// ctxProvider is a storage provider with hooks. The hooks let a test block a call.
type ctxProvider struct {
	provider.UnimplementedProviderAPIServer
	endpoint string
	// onDownload runs at the start of InitiateFileDownload.
	onDownload func(ctx context.Context) error

	mu       sync.Mutex
	tokens   []string
	autoprop []string
}

func (p *ctxProvider) InitiateFileDownload(ctx context.Context, _ *provider.InitiateFileDownloadRequest) (*provider.InitiateFileDownloadResponse, error) {
	md, _ := grpcmetadata.FromIncomingContext(ctx)
	p.mu.Lock()
	p.tokens = append(p.tokens, md.Get(ctxpkg.TokenHeader)...)
	for key := range md {
		if strings.HasPrefix(key, autoprop.GRPCAutoPropPrefix) {
			p.autoprop = append(p.autoprop, key)
		}
	}
	p.mu.Unlock()
	if p.onDownload != nil {
		if err := p.onDownload(ctx); err != nil {
			return nil, err
		}
	}
	return &provider.InitiateFileDownloadResponse{
		Status:    &rpc.Status{Code: rpc.Code_CODE_OK},
		Protocols: []*provider.FileDownloadProtocol{{Protocol: "spaces", DownloadEndpoint: p.endpoint}},
	}, nil
}

func (p *ctxProvider) InitiateFileUpload(context.Context, *provider.InitiateFileUploadRequest) (*provider.InitiateFileUploadResponse, error) {
	return &provider.InitiateFileUploadResponse{
		Status:    &rpc.Status{Code: rpc.Code_CODE_OK},
		Protocols: []*provider.FileUploadProtocol{{Protocol: "simple", UploadEndpoint: p.endpoint}},
	}, nil
}

func (p *ctxProvider) seenAutoprop() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.autoprop...)
}

func (p *ctxProvider) seenTokens() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.tokens...)
}

// newCallerContextRig starts a gateway, a provider and a data server. The
// data server calls onData at the start of each HTTP request.
func newCallerContextRig(t *testing.T, onData func(r *http.Request)) (*CS3, *ctxProvider) {
	t.Helper()

	data := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if onData != nil {
			onData(r)
		}
		w.Header().Set("Last-Modified", time.Now().Format(time.RFC1123Z))
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(data.Close)

	prov := &ctxProvider{endpoint: data.URL}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := grpc.NewServer()
	gateway.RegisterGatewayAPIServer(s, &respondingGateway{})
	provider.RegisterProviderAPIServer(s, prov)
	go func() { _ = s.Serve(lis) }()
	addr := lis.Addr().String()
	t.Cleanup(func() {
		s.Stop()
		pool.RemoveSelector("GatewaySelector" + addr)
		pool.RemoveSelector("StorageProviderSelector" + addr)
	})

	return systemUserCS3(addr, 5*time.Second), prov
}

// returnsWithin fails the test when call does not return within d.
func returnsWithin(t *testing.T, d time.Duration, call func() error) error {
	t.Helper()
	errCh := make(chan error, 1)
	go func() { errCh <- call() }()
	select {
	case err := <-errCh:
		return err
	case <-time.After(d):
		t.Fatal("the call did not return: the context of the caller does not reach it")
		return nil
	}
}

func TestCancelOfTheCallerReachesTheGRPCCall(t *testing.T) {
	entered := make(chan struct{})
	var once sync.Once
	cs3, prov := newCallerContextRig(t, nil)
	prov.onDownload = func(ctx context.Context) error {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-entered:
			cancel()
		case <-t.Context().Done():
		}
	}()

	err := returnsWithin(t, 10*time.Second, func() error {
		_, err := cs3.Download(ctx, DownloadRequest{Path: "/f"})
		return err
	})

	require.Error(t, err)
}

func TestDeadlineOfTheCallerReachesTheGRPCCall(t *testing.T) {
	cs3, prov := newCallerContextRig(t, nil)
	prov.onDownload = func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	err := returnsWithin(t, 10*time.Second, func() error {
		_, err := cs3.Download(ctx, DownloadRequest{Path: "/f"})
		return err
	})

	require.Error(t, err)
}

func TestDeadlineOfTheCallerReachesTheHTTPGet(t *testing.T) {
	release := make(chan struct{})
	cs3, _ := newCallerContextRig(t, func(r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	// Cleanups run in reverse order. This one runs before the data server
	// closes. A server does not see the end of a PUT request that it did not read.
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	err := returnsWithin(t, 10*time.Second, func() error {
		_, err := cs3.Download(ctx, DownloadRequest{Path: "/f"})
		return err
	})

	require.Error(t, err)
}

func TestCancelOfTheCallerDoesNotStopTheUpload(t *testing.T) {
	cs3, _ := newCallerContextRig(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := cs3.Upload(ctx, UploadRequest{Path: "/f", Content: []byte("{}")})

	require.NoError(t, err)
}

func TestWriteTimeoutBoundsTheUpload(t *testing.T) {
	release := make(chan struct{})
	cs3, _ := newCallerContextRig(t, func(r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	// This cleanup runs before the data server closes.
	t.Cleanup(func() { close(release) })
	cs3.writeTimeout = 200 * time.Millisecond

	err := returnsWithin(t, 10*time.Second, func() error {
		_, err := cs3.Upload(context.Background(), UploadRequest{Path: "/f", Content: []byte("{}")})
		return err
	})

	require.Error(t, err)
}

// A gateway that never answers Authenticate ends with the cancel of the caller.
func TestCancelOfTheCallerReachesTheAuthenticateCall(t *testing.T) {
	gw := &blockingGateway{entered: make(chan struct{}, 1)}
	cs3 := systemUserCS3(startGateway(t, gw), 30*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-gw.entered:
			cancel()
		case <-t.Context().Done():
		}
	}()

	err := returnsWithin(t, 10*time.Second, func() error {
		_, err := cs3.Stat(ctx, "/f")
		return err
	})

	require.Error(t, err)
}

func TestAutopropOfTheCallerDoesNotReachTheStorage(t *testing.T) {
	cs3, prov := newCallerContextRig(t, nil)
	ctx := autoprop.AppendMetaToContext(context.Background(), "initiator", "caller")

	authCtx, err := cs3.getAuthContext(ctx)
	require.NoError(t, err)
	meta := autoprop.GetMetaFromContext(authCtx)
	require.NotNil(t, meta)
	assert.Zero(t, meta.Len(), "the autoprop meta of the caller must not reach the new context")
	assert.Equal(t, 1, autoprop.GetMetaFromContext(ctx).Len(), "the meta of the caller stays unchanged")

	_, err = cs3.Download(ctx, DownloadRequest{Path: "/f"})
	require.NoError(t, err)
	assert.Empty(t, prov.seenAutoprop())
}

// failingGateway answers Authenticate with an error status.
type failingGateway struct {
	gateway.UnimplementedGatewayAPIServer
}

func (g *failingGateway) Authenticate(context.Context, *gateway.AuthenticateRequest) (*gateway.AuthenticateResponse, error) {
	return &gateway.AuthenticateResponse{Status: &rpc.Status{Code: rpc.Code_CODE_PERMISSION_DENIED}}, nil
}

func TestFailedAuthenticateReturnsNoContext(t *testing.T) {
	cs3 := systemUserCS3(startGateway(t, &failingGateway{}), 5*time.Second)
	ctx := grpcmetadata.AppendToOutgoingContext(context.Background(), ctxpkg.TokenHeader, "caller-token")
	ctx = ctxpkg.ContextSetToken(ctx, "caller-token")

	authCtx, err := cs3.getAuthContext(ctx)

	require.Error(t, err)
	assert.Nil(t, authCtx, "no context with the token of the caller comes back")
}

func TestOutgoingTokenWithoutTokenReturnsError(t *testing.T) {
	_, err := outgoingToken(context.Background())
	require.Error(t, err)

	ctx := grpcmetadata.AppendToOutgoingContext(context.Background(), ctxpkg.TokenHeader, "tkn")
	tkn, err := outgoingToken(ctx)
	require.NoError(t, err)
	assert.Equal(t, "tkn", tkn)
}

func TestTheTokenOfTheCallerDoesNotReachTheStorage(t *testing.T) {
	cs3, prov := newCallerContextRig(t, nil)
	ctx := grpcmetadata.AppendToOutgoingContext(context.Background(), ctxpkg.TokenHeader, "caller-token")
	ctx = ctxpkg.ContextSetToken(ctx, "caller-token")

	authCtx, err := cs3.getAuthContext(ctx)
	require.NoError(t, err)
	tkn, _ := ctxpkg.ContextGetToken(authCtx)
	assert.Equal(t, "a-machine-auth-token", tkn, "the token value in the context is the machine token")

	_, err = cs3.Download(ctx, DownloadRequest{Path: "/f"})
	require.NoError(t, err)
	assert.Equal(t, []string{"a-machine-auth-token"}, prov.seenTokens())
}
