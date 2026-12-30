// How the tests of this package call a service: through the server that every deployment uses.

package rest

import (
	"net/http"
	"net/http/httptest"
	"path"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
)

// rpc calls a method of a service with a body of JSON.
func (l client) rpc(m rpc.Mount, method, body string) *httptest.ResponseRecorder {
	l.t.Helper()
	srv := rpc.NewServer(nil)
	var at string
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) {
		p, h := m(opts...)
		at = p
		return p, h
	})
	r := httptest.NewRequestWithContext(l.t.Context(), http.MethodPost, path.Join(at, method), strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Mux.ServeHTTP(w, r)
	return w
}

// answered reads the answer of a call into out and returns its status. A refusal goes to the log of the test.
func (l client) answered(method string, w *httptest.ResponseRecorder, out proto.Message) int {
	l.t.Helper()
	if w.Code != http.StatusOK {
		l.t.Log(method, w.Body.String())
	} else if err := protojson.Unmarshal(w.Body.Bytes(), out); err != nil {
		l.t.Fatal(err)
	}
	return w.Code
}
