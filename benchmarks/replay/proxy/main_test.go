// Tests of the proxy against a made-up provider.

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/replay"
)

// post sends a request to the proxy and returns the status and the answer.
func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(url+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// TestProxy fixes each request, waits for a busy provider, keeps whole answers only and stops at the budget.
func TestProxy(t *testing.T) {
	var seen []map[string]any
	finish := "stop"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&req)
		seen = append(seen, req)
		if len(seen) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Error("the key was not sent")
		}
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"` + finish + `"}],"usage":{"cost":0.4}}`))
	}))
	defer up.Close()
	p := &proxy{upstream: up.URL, key: "k", dir: t.TempDir(), seed: 7, budget: replay.NewBudget(1.3),
		wait: time.Millisecond, with: fields{}}
	if p.with.Set("x") == nil || p.with.Set(`m={"reasoning":{"effort":"low"}}`) != nil {
		t.Fatal("reading -with")
	}
	srv := httptest.NewServer(p)
	defer srv.Close()

	for range 2 {
		if code, _ := post(t, srv.URL, `{"model":"m","temperature":1,"messages":[]}`); code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
	}
	if len(seen) != 2 {
		t.Fatalf("asked %d times, want a refusal and one answer that is then kept", len(seen))
	}
	if r := seen[1]; r["temperature"] != 0.0 || r["seed"] != 7.0 || r["reasoning"] == nil {
		t.Errorf("request %v", r)
	}
	finish = "length"
	post(t, srv.URL, `{"model":"cut"}`)
	post(t, srv.URL, `{"model":"cut"}`)
	if len(seen) != 4 {
		t.Errorf("an answer that was cut off was kept")
	}
	if code, _ := post(t, srv.URL, `{"model":"new"}`); code != http.StatusPaymentRequired {
		t.Errorf("status %d past the budget", code)
	}
	if code, _ := post(t, srv.URL, `{"model":"m","stream":true}`); code != http.StatusBadRequest {
		t.Errorf("status %d for a stream", code)
	}
}

// TestVary asks the same three times: each time with another seed, and in a second run each answer is a kept one.
func TestVary(t *testing.T) {
	var seeds []any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&req)
		seeds = append(seeds, req["seed"])
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop"}]}`))
	}))
	defer up.Close()
	dir := t.TempDir()
	for range 2 {
		srv := httptest.NewServer(&proxy{upstream: up.URL, dir: dir, seed: 7, budget: replay.NewBudget(1), vary: true,
			came: map[string]int{}})
		for range 3 {
			post(t, srv.URL, `{"model":"m"}`)
		}
		srv.Close()
	}
	if !slices.Equal(seeds, []any{7.0, 8.0, 9.0}) {
		t.Errorf("seeds %v", seeds)
	}
}

// TestCallsAtOnceStayInTheBudget sends 40 different requests at once with a budget of $1. Each costs $0.50.
func TestCallsAtOnceStayInTheBudget(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop"}],"usage":{"cost":0.5}}`))
	}))
	defer up.Close()
	p := &proxy{upstream: up.URL, dir: t.TempDir(), budget: replay.NewBudget(1)}
	srv := httptest.NewServer(p)
	defer srv.Close()
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() { post(t, srv.URL, `{"model":"m","n":`+strconv.Itoa(i)+`}`) })
	}
	wg.Wait()
	if p.asked != 2 || p.budget.Spent() != 1 {
		t.Errorf("spent $%.2f on %d calls", p.budget.Spent(), p.asked)
	}
}
