// The body of a request: how large it may be, and reading it once for everybody who looks at it.

package rest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

const (
	uploadsPath   = "/ui/uploads" // its body is a file, not JSON
	documentsPath = "/documents"  // its body carries the text of a document
	megabyte      = 1 << 20
	smallBody     = 4 * megabyte // the most that a request without a document may send
)

// limitBody bounds what is read of a request's body. A file may be as large as uploads.max_mb, a document sent as JSON
// may need more than twice its size for the escapes, and everything else is small.
func limitBody(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if r.Body == nil || r.Body == http.NoBody {
		return
	}
	limit := int64(smallBody)
	switch r.URL.Path {
	case uploadsPath:
		limit = uploadLimit(ctx, r)
	case documentsPath:
		limit += 2 * uploadLimit(ctx, r)
	}
	r.Body = &boundedBody{ReadCloser: http.MaxBytesReader(w, r.Body, limit), limit: limit, says: r.ContentLength}
}

// uploadLimit is the size of the largest file the stored settings take, or less when the Argus-Settings header says so.
func uploadLimit(ctx context.Context, r *http.Request) int64 {
	if o, err := rpc.WithOverrides(ctx, r.Header.Get(rpc.SettingsHeader)); err == nil {
		ctx = o
	}
	return int64(kset.Effective(ctx).GetUploads().GetMaxMb()) * megabyte
}

// boundedBody is a body that was not read yet, its limit and the length the caller announced.
type boundedBody struct {
	io.ReadCloser
	limit, says int64
}

// readBody is a body that was read, for the next reader.
type readBody struct {
	*bytes.Reader
	raw []byte
}

// Close does nothing.
func (*readBody) Close() error {
	return nil
}

// bodyOf reads the body of a request, once. A body over the limit is a 413, and one that breaks off is a 400.
func bodyOf(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	if b, ok := r.Body.(*readBody); ok {
		return b.raw, nil
	}
	if b, ok := r.Body.(*boundedBody); ok && b.says > b.limit {
		return nil, tooLarge(r, b.limit)
	}
	raw, err := io.ReadAll(r.Body)
	var over *http.MaxBytesError
	switch {
	case errors.As(err, &over):
		return nil, tooLarge(r, over.Limit)
	case err != nil:
		return nil, status(http.StatusBadRequest, "the body of the request could not be read: %v", err)
	}
	r.Body = &readBody{Reader: bytes.NewReader(raw), raw: raw}
	return raw, nil
}

// tooLarge is the refusal of a body over the limit.
func tooLarge(r *http.Request, limit int64) error {
	what := "The request"
	if r.URL.Path == uploadsPath {
		what = ingest.CleanName(r.URL.Query().Get("name"))
	}
	return status(http.StatusRequestEntityTooLarge, "%s is larger than %d MB.", what, limit/megabyte)
}
