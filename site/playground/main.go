//go:build js && wasm

// Argus in a browser: the whole of core, compiled to WebAssembly, for the page of the docs site where visitors try it.
// It keeps everything in memory, calls no model and opens no connection. JavaScript calls argus.request with what a
// fetch would have sent and gets back what the server would have answered.
package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"syscall/js"

	"github.com/gstamatakis95/argus-knowledge-base/ports/blob"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// main opens core in memory, hands its request function to the page and never returns.
func main() {
	ctx := context.Background()
	srv, err := server.Open(ctx, server.Options{DatabaseURL: "memory://", Version: "in your browser",
		Blobs: blob.NewMemory()})
	if err != nil {
		js.Global().Get("argus").Call("failed", err.Error())
		return
	}
	go func() {
		if err := srv.Work(ctx); err != nil {
			js.Global().Get("console").Call("error", err.Error())
		}
	}()
	h := srv.Handler()
	js.Global().Get("argus").Set("request", js.FuncOf(func(_ js.Value, a []js.Value) any {
		r := request(a[0])
		done := a[1]
		go answer(h, r, done)
		return nil
	}))
	js.Global().Get("argus").Call("ready")
	select {}
}

// request turns {method, url, headers, body} into a request.
func request(v js.Value) *http.Request {
	body := make([]byte, v.Get("body").Get("length").Int())
	js.CopyBytesToGo(body, v.Get("body"))
	r := httptest.NewRequest(v.Get("method").String(), v.Get("url").String(), bytes.NewReader(body))
	headers := v.Get("headers")
	for i := range headers.Length() {
		r.Header.Set(headers.Index(i).Index(0).String(), headers.Index(i).Index(1).String())
	}
	return r
}

// answer serves a request and calls done(status, headers, body).
func answer(h http.Handler, r *http.Request, done js.Value) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	headers := []any{}
	for k, vs := range w.Header() {
		for _, v := range vs {
			headers = append(headers, []any{k, v})
		}
	}
	out := js.Global().Get("Uint8Array").New(w.Body.Len())
	js.CopyBytesToJS(out, w.Body.Bytes())
	done.Invoke(w.Code, js.ValueOf(headers), out)
}
