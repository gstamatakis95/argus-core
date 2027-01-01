// Command proxy makes the model calls of a program that is not ours repeatable, such as another project's benchmark. It
// speaks the chat completions protocol of OpenAI on this machine: it sets the temperature to 0 and a seed, pins what
// -with says for a model, and keeps every answer on disk. The second run of the same benchmark gets the kept answers
// and costs nothing. With -vary a request that comes again in one run gets another seed. Only the proxy needs the key,
// which it reads from the file that -key-file names.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/replay"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
)

// tries is how often a request is sent when the provider is busy.
const tries = 8

// longestWait is the longest pause between two tries. Most providers count requests by the minute.
const longestWait = time.Minute

// patience is how long one try may take. An answer that hangs at the provider is asked for again.
const patience = 2 * time.Minute

// longest is how large a request or an answer may be.
const longest = 32 << 20

// fields are the parameters set for a model, whatever the program asked for.
type fields map[string]map[string]any

// String is what the flag shows.
func (f fields) String() string { return "" }

// Set reads one entry: model={"reasoning": {"effort": "low"}}.
func (f fields) Set(s string) error {
	model, text, _ := strings.Cut(s, "=")
	set := map[string]any{}
	if err := json.Unmarshal([]byte(text), &set); err != nil || model == "" {
		return fmt.Errorf("%q is not model={...}", s)
	}
	f[model] = set
	return nil
}

// proxy answers from its folder, and asks upstream for the rest within a budget.
type proxy struct {
	upstream, key, dir string
	with               fields
	seed               int
	vary               bool
	came               map[string]int // how often each request came, for vary
	budget             *replay.Budget
	wait               time.Duration
	once               replay.Once[*answer]

	mu    sync.Mutex
	asked int
	kept  int
}

// answer is a reply of upstream.
type answer struct {
	status int
	body   []byte
}

// reply is what the proxy reads of an answer.
type reply struct {
	Choices []struct {
		Finish string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		Cost float64 `json:"cost"`
	} `json:"usage"`
}

// main serves until it is stopped.
func main() {
	p := &proxy{with: fields{}, came: map[string]int{}, wait: 5 * time.Second}
	addr := flag.String("addr", "127.0.0.1:8099", "where to listen")
	flag.StringVar(&p.upstream, "upstream", "https://openrouter.ai/api/v1", "the API to ask")
	flag.StringVar(&p.dir, "answers", ".argus/proxy", "folder of the kept answers")
	flag.IntVar(&p.seed, "seed", 7, "the seed of every request")
	flag.BoolVar(&p.vary, "vary", false, "give a request that comes again the next seed, and so a new answer")
	budget := flag.Float64("budget", 1, "dollars this run may spend, kept answers are free")
	flag.Var(p.with, "with", `parameters for a model, model={"provider": {"only": ["..."]}} (repeatable)`)
	file := flag.String("key-file", "~/.argus/openrouter.key", "the file with the key of the API")
	flag.Parse()
	var err error
	if p.key, err = config.Credential(*file, "-key-file"); err != nil {
		log.Fatal(err)
	}
	p.budget = replay.NewBudget(*budget)
	srv := &http.Server{Addr: *addr, Handler: p, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("listening on http://%s/v1", *addr)
	log.Fatal(srv.ListenAndServe())
}

// ServeHTTP answers POST .../chat/completions, and GET /spend with what this run cost.
func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/spend" {
		p.mu.Lock()
		defer p.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"cost_usd": p.budget.Spent(), "asked": p.asked, "kept": p.kept})
		return
	}
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.NotFound(w, r)
		return
	}
	body, err := p.fixed(http.MaxBytesReader(w, r.Body, longest))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	sum := sha256.Sum256(body)
	name := hex.EncodeToString(sum[:])
	a, err := p.once.Do(name, func() (*answer, error) {
		return p.answer(context.WithoutCancel(r.Context()), name, body)
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_, _ = w.Write(a.body)
}

// nth is how often a request came before, when that matters.
func (p *proxy) nth(body []byte) int {
	if !p.vary {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.came[string(body)]++
	return p.came[string(body)] - 1
}

// fixed is the request with everything set that makes it repeatable. Keys come out sorted, so that equal requests have
// equal text.
func (p *proxy) fixed(r io.Reader) ([]byte, error) {
	req := map[string]any{}
	d := json.NewDecoder(r)
	d.UseNumber()
	if err := d.Decode(&req); err != nil {
		return nil, err
	}
	if req["stream"] == true {
		return nil, errors.New("streams are not kept, ask without stream")
	}
	req["temperature"], req["seed"] = 0, p.seed
	model, _ := req["model"].(string)
	for k, v := range p.with[model] {
		req[k] = v
	}
	b, err := json.Marshal(req)
	if n := p.nth(b); err == nil && n > 0 {
		req["seed"] = p.seed + n
		return json.Marshal(req)
	}
	return b, err
}

// answer is the kept answer, or a new one. Only a whole answer is kept.
func (p *proxy) answer(ctx context.Context, name string, body []byte) (*answer, error) {
	path := filepath.Join(p.dir, name[:2], name+".json")
	if b, err := os.ReadFile(filepath.Clean(path)); err == nil {
		p.count(true)
		return &answer{http.StatusOK, b}, nil
	}
	if p.budget.Reserve() != nil {
		return &answer{http.StatusPaymentRequired, []byte(`{"error":{"message":"the budget of this run is spent"}}`)},
			nil
	}
	a, got, err := p.paid(ctx, body)
	if err != nil || a.status != http.StatusOK {
		return a, err
	}
	p.count(false)
	if len(got.Choices) == 0 {
		return &answer{http.StatusBadGateway, a.body}, nil
	}
	if got.Choices[0].Finish != "stop" {
		return a, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	return a, os.WriteFile(path, a.body, 0o600)
}

// paid sends a request that the budget has room for, and settles what it cost.
func (p *proxy) paid(ctx context.Context, body []byte) (a *answer, got reply, err error) {
	defer func() { p.budget.Settle(got.Usage.Cost, err == nil && a.status == http.StatusOK) }()
	if a, err = p.ask(ctx, body); err == nil && a.status == http.StatusOK {
		err = json.Unmarshal(a.body, &got)
	}
	return a, got, err
}

// count notes one answer.
func (p *proxy) count(kept bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if kept {
		p.kept++
	} else {
		p.asked++
	}
	if n := p.kept + p.asked; n%100 == 0 {
		log.Printf("%d answers, %d of them kept ones, $%.4f", n, p.kept, p.budget.Spent())
	}
}

// ask sends a request, again after a pause while the provider is busy or failing.
func (p *proxy) ask(ctx context.Context, body []byte) (*answer, error) {
	for i := 1; ; i++ {
		a, pause, err := p.send(ctx, body)
		busy := err != nil || a.status == http.StatusTooManyRequests || a.status >= http.StatusInternalServerError
		if !busy || i == tries {
			return a, err
		}
		if err != nil {
			log.Printf("try %d failed: %v", i, err)
		} else {
			log.Printf("try %d refused with status %d", i, a.status)
		}
		time.Sleep(max(pause, min(p.wait<<(i-1), longestWait)))
	}
}

// send sends a request once. The pause is how long the provider asks to wait, 0 when it does not say.
func (p *proxy) send(ctx context.Context, body []byte) (*answer, time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.upstream+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, longest))
	secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
	return &answer{resp.StatusCode, b}, time.Duration(min(secs, 60)) * time.Second, err
}
