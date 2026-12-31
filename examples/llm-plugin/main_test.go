// Tests that the example plug-in serves its three capabilities through the port's plug-in client.

package main

import (
	"context"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/providers"
	"github.com/gstamatakis95/argus-knowledge-base/ports/porttest"
)

// TestEcho dials the plug-in and calls stream, embed and decide on it.
func TestEcho(t *testing.T) {
	calls := rpc.NewServer(nil)
	calls.Mount(providers.Calls(echo{emb: textutil.NewLabelEmbedder(8)})...)
	srv := httptest.NewServer(calls.Mux)
	defer srv.Close()
	ctx := context.Background()
	p, err := llmgateway.DialPlugin(ctx, srv.Client(), srv.URL, connect.WithProtoJSON())
	if err != nil {
		t.Fatal(err)
	}
	porttest.Model(t, p)
	if len(p.Info().GetCapabilities()) != 3 {
		t.Fatalf("capabilities %v", p.Info())
	}
	var deltas string
	req := &gatewayv1.GenerateRequest{Messages: []*gatewayv1.Message{{Role: "user",
		Content: []*gatewayv1.ContentPart{llmgateway.TextPart("hello plug-in world")}}}}
	err = p.Stream(ctx, req, func(ev *gatewayv1.StreamEvent) error {
		deltas += ev.GetTextDelta()
		return nil
	})
	if err != nil || deltas != "hello plug-in world" {
		t.Fatalf("%q %v", deltas, err)
	}
	e, err := p.Embed(ctx, &gatewayv1.EmbedRequest{Texts: []string{"a"}})
	if err != nil || len(e.GetVectors()[0].GetValues()) != 8 {
		t.Fatalf("%v %v", e, err)
	}
	d, err := p.Decide(ctx, &gatewayv1.DecideRequest{Options: []string{"billing", "outage"}, Input: "the outage again"})
	if err != nil || d.GetChoice() != "outage" {
		t.Fatalf("%v %v", d, err)
	}
}
