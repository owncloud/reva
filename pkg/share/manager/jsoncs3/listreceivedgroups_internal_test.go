package jsoncs3

import (
	"bytes"
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/owncloud/reva/v2/pkg/appctx"
	"github.com/owncloud/reva/v2/pkg/storage/utils/metadata"
	"github.com/rs/zerolog"
)

// Break: ListReceivedShares reads the share list of each group one after the
// other. A user in many groups then waits one storage round trip for each
// group. Break 2: the reads have no limit, so MaxConcurrency does not limit
// the parallel storage calls.
func TestListReceivedSharesReadsTheGroupsInParallel(t *testing.T) {
	const groups = 6
	for _, tc := range []struct {
		maxConcurrency int
		wantPeak       int32
	}{
		// The groups and the received states of the user.
		{maxConcurrency: 0, wantPeak: groups + 1},
		{maxConcurrency: 3, wantPeak: 3},
	} {
		t.Run(fmt.Sprintf("MaxConcurrency=%d", tc.maxConcurrency), func(t *testing.T) {
			g := NewWithT(t)
			f := newBatchFixture(t)
			memberOf := make([]string, groups)
			for i := range memberOf {
				memberOf[i] = fmt.Sprintf("group%d", i)
				f.share(t, ctxOf("admin"), i, groupGrantee(memberOf[i]), nil)
			}
			fs := &inFlightStorage{Storage: f.storage}
			m, err := New(fs, nil, 0, nopStream{}, tc.maxConcurrency)
			g.Expect(err).ToNot(HaveOccurred())

			received, err := m.ListReceivedShares(ctxOf("member", memberOf...), nil, nil)

			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(received).To(HaveLen(groups))
			g.Expect(atomic.LoadInt32(&fs.max)).To(Equal(tc.wantPeak))
		})
	}
}

// panicStorage panics in the Download of one path.
type panicStorage struct {
	metadata.Storage
	path string
}

func (p *panicStorage) Download(ctx context.Context, req metadata.DownloadRequest) (*metadata.DownloadResponse, error) {
	if req.Path == p.path {
		panic("bad document")
	}
	return p.Storage.Download(ctx, req)
}

// Break: a read in the parallel step panics. The document store reads in a
// goroutine of singleflight, out of reach of the recover of runAll and of the
// gRPC recovery interceptor, so the panic stops the sharing service.
// Break 2: the panic becomes an error, but no code logs it. The
// usershareprovider drops the error, so the stack and the user are lost.
func TestListReceivedSharesReturnsAnErrorWhenAReadPanics(t *testing.T) {
	g := NewWithT(t)
	f := newBatchFixture(t)
	m, err := New(&panicStorage{Storage: f.storage, path: "/users/member/received.json"}, nil, 0, nopStream{}, 0)
	g.Expect(err).ToNot(HaveOccurred())

	var logs bytes.Buffer
	log := zerolog.New(&logs)

	_, err = m.ListReceivedShares(appctx.WithLogger(ctxOf("member", "group0"), &log), nil, nil)

	g.Expect(err).To(HaveOccurred())
	g.Expect(err.Error()).ToNot(ContainSubstring("goroutine"), "the stack belongs in the log, not in the error and the span")
	g.Expect(logs.String()).To(SatisfyAll(
		ContainSubstring(`"level":"error"`),
		ContainSubstring(`"userid":"member"`),
		ContainSubstring(`"handler":"ListReceivedShares"`),
		ContainSubstring(`"stack":"goroutine`),
	))
}

// A null space in received.json made the old decoder panic. The decoder of
// the document store reads it as an empty space.
func TestListReceivedSharesReadsANullSpaceInReceivedJSON(t *testing.T) {
	g := NewWithT(t)
	f := newBatchFixture(t)
	ctx := context.Background()
	g.Expect(f.storage.MakeDirIfNotExist(ctx, "/users/member")).To(Succeed())
	g.Expect(f.storage.SimpleUpload(ctx, "/users/member/received.json",
		[]byte(`{"Spaces":{"storageid$spaceid":null}}`))).To(Succeed())
	m, err := New(f.storage, nil, 0, nopStream{}, 0)
	g.Expect(err).ToNot(HaveOccurred())

	received, err := m.ListReceivedShares(ctxOf("member", "group0"), nil, nil)

	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(received).To(BeEmpty())
}
