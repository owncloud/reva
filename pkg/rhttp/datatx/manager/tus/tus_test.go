package tus

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/rs/zerolog"
	tusd "github.com/tus/tusd/v2/pkg/handler"

	"github.com/owncloud/reva/v2/pkg/events"
	"github.com/owncloud/reva/v2/pkg/storage"
	"github.com/owncloud/reva/v2/pkg/upload"
)

type stubUpload struct{ info tusd.FileInfo }

func (u *stubUpload) GetInfo(context.Context) (tusd.FileInfo, error) { return u.info, nil }

func (u *stubUpload) WriteChunk(_ context.Context, _ int64, src io.Reader) (int64, error) {
	return io.Copy(io.Discard, src)
}

func (u *stubUpload) GetReader(context.Context) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func (u *stubUpload) FinishUpload(context.Context) error { return nil }

type stubCoordinator struct{ up tusd.Upload }

func (c *stubCoordinator) GetUpload(context.Context, string) (tusd.Upload, error) {
	if c.up == nil {
		return nil, tusd.ErrNotFound
	}
	return c.up, nil
}

func (c *stubCoordinator) UseIn(composer *tusd.StoreComposer) { composer.UseCore(c) }

func (c *stubCoordinator) NewUpload(context.Context, tusd.FileInfo) (tusd.Upload, error) {
	return nil, tusd.ErrNotFound
}

func (c *stubCoordinator) InitiateUpload(context.Context, *provider.Reference, int64, map[string]string) (map[string]string, error) {
	return nil, nil
}

func (c *stubCoordinator) ListUploadSessions(context.Context, storage.UploadSessionFilter) ([]storage.UploadSession, error) {
	return nil, nil
}

func (c *stubCoordinator) Upload(context.Context, upload.Request, upload.FinishedFunc) (*provider.ResourceInfo, error) {
	return nil, nil
}

func (c *stubCoordinator) StartPostprocessing(events.Consumer, upload.AsyncConf) error { return nil }

func TestPatchCompletedUploadReturns404(t *testing.T) {
	log := zerolog.Nop()
	for _, tc := range []struct {
		name       string
		up         tusd.Upload
		offset     string
		wantStatus int
	}{
		{
			name:       "completed session pending postprocessing",
			up:         &stubUpload{info: tusd.FileInfo{ID: "id", Size: 10, Offset: 10}},
			offset:     "3",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "completed session retried at final offset",
			up:         &stubUpload{info: tusd.FileInfo{ID: "id", Size: 10, Offset: 10}},
			offset:     "10",
			wantStatus: http.StatusNoContent,
		},
		{
			name:       "session already cleaned up",
			offset:     "3",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "incomplete session",
			up:         &stubUpload{info: tusd.FileInfo{ID: "id", Size: 10, Offset: 3}},
			offset:     "3",
			wantStatus: http.StatusNoContent,
		},
		{
			name:       "deferred length session",
			up:         &stubUpload{info: tusd.FileInfo{ID: "id", SizeIsDeferred: true, Offset: 3}},
			offset:     "3",
			wantStatus: http.StatusNoContent,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := New(map[string]interface{}{}, nil, &log)
			if err != nil {
				t.Fatal(err)
			}
			h, err := m.Handler(&stubCoordinator{up: tc.up}, nil)
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(h)
			defer srv.Close()

			req, err := http.NewRequest(http.MethodPatch, srv.URL+"/files/id", strings.NewReader("0000000"))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Tus-Resumable", "1.0.0")
			req.Header.Set("Content-Type", "application/offset+octet-stream")
			req.Header.Set("Upload-Offset", tc.offset)

			res, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", res.StatusCode, tc.wantStatus)
			}
		})
	}
}
