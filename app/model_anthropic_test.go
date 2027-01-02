package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/superquail/quailharness/core"
)

func writeMessagesEvents(w io.Writer, events ...string) {
	for _, event := range events {
		fmt.Fprintf(w, "data: %s\n\n", event)
	}
}

func TestAnthropicProviderAndCacheLedger(t *testing.T) {
	ctx := integrationContext(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "local-only" || r.Header.Get("Authorization") != "" || r.Header.Get("anthropic-version") == "" {
			t.Error("unexpected provider headers")
		}
		switch r.URL.Path {
		case "/v1/models":
			switch r.URL.Query().Get("after_id") {
			case "":
				io.WriteString(w, `{"data":[{"id":"test"}],"last_id":"a+b","has_more":true}`)
			case "a+b":
				io.WriteString(w, `{"data":[{"id":"other"}],"last_id":"other","has_more":false}`)
			default:
				t.Error("unexpected cursor")
			}
		case "/v1/messages":
			w.Header().Set("request-id", "remote")
			io.WriteString(w, `{"type":"message","id":"msg","role":"assistant","model":"actual","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":2,"cache_creation_input_tokens":3,"cache_read_input_tokens":5}}`)
		default:
			t.Error(r.URL)
		}
	}))
	defer server.Close()
	e := mustOpen(t, Config{DataDir: t.TempDir(), HTTPClient: server.Client(), Credentials: CredentialFunc(func(_ context.Context, ref string) (string, error) {
		if ref != "local" {
			return "", core.ErrDenied
		}
		return "local-only", nil
	})})
	provider, err := e.Models().SaveProvider(ctx, Provider{Name: "local", Endpoint: server.URL, Protocol: "anthropic", CredentialRef: "local"})
	if err != nil {
		t.Fatal(err)
	}
	models, err := e.Models().Discover(ctx, provider.ID)
	if err != nil || len(models) != 2 || models[0].RemoteID != "test" || models[1].RemoteID != "other" {
		t.Fatal(models, err)
	}
	info, err := e.Models().Save(ctx, models[0])
	if err != nil {
		t.Fatal(err)
	}
	read, write := int64(100000), int64(2000000)
	price := PriceVersion{ModelID: info.ID, Revision: "test", InputMicroUSDPerMillion: 1000000, OutputMicroUSDPerMillion: 3000000, CacheReadMicroUSDPerMillion: &read, CacheWriteMicroUSDPerMillion: &write}
	for range 2 {
		if _, err = e.SetPrice(ctx, price); err != nil {
			t.Fatal(err)
		}
	}
	result, err := mustCreate(t, e, SessionConfig{ModelID: info.ID}).Chat(ctx, "request")
	if err != nil || result.Text != "ok" || number(result.Usage.CostMicroUSD) != 17 || number(result.Usage.CacheReadTokens) != 5 || number(result.Usage.CacheWriteTokens) != 3 {
		t.Fatal(result, err)
	}
	page, err := e.UsageRecords(ctx, result.RunID, Page{})
	if err != nil || len(page.Items) != 1 || number(page.Items[0].CacheReadTokens) != 5 || number(page.Items[0].CacheWriteTokens) != 3 || number(page.Items[0].CostMicroUSD) != 17 {
		t.Fatal(page, err)
	}
	price.CacheWriteMicroUSDPerMillion = nil
	if _, ok := price.charge(result.Usage); ok || !exceedsReserved(result.Usage, usageHold{}, Budget{Tokens: 13}) || exceedsReserved(result.Usage, usageHold{}, Budget{Tokens: 14}) {
		t.Fatal("missing cache tariff or incorrect token accounting")
	}
}
