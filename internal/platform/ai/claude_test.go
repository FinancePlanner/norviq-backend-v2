package ai

import (
	"context"
	"strings"
	"testing"
)

func TestClaudeClientNoWebSearch(t *testing.T) {
	// Web search on in config must not leak into the plain client.
	cfg := trialConfig(true)
	cfg.AnthropicTier.Anthropic.WebSearch = &WebSearchOptions{MaxUses: 3}
	c := ClaudeClient(cfg, ClientRequest{MaxTokens: 8000, Logger: quiet})
	if c == nil {
		t.Fatal("want a client with a usable trial tier")
	}
	if c.Options.WebSearch != nil {
		t.Fatal("web search must be nil")
	}
	eq(t, c.MaxTokens, 8000)
	eq(t, c.Model, "claude-haiku-5-5")
	if cfg.AnthropicTier.Anthropic.WebSearch == nil {
		t.Fatal("shared tier was changed")
	}

	// Independent of the web-search switch.
	if ClaudeClient(trialConfig(false), ClientRequest{}) == nil {
		t.Fatal("ANTHROPIC_WEB_SEARCH off must not disable the plain client")
	}
	if ClaudeClient(ProviderConfig{}, ClientRequest{}) != nil {
		t.Fatal("no trial tier should be nil")
	}
	unusable := trialConfig(true)
	unusable.AnthropicTier.APIKey = ""
	if ClaudeClient(unusable, ClientRequest{}) != nil {
		t.Fatal("unusable tier should be nil")
	}
}

func TestClaudeClientRoundTripSendsNoSamplingOrTools(t *testing.T) {
	stub := newStub(t, stubReply{200, anthropicReply(`[{"type":"text","text":"{\"a\":\"b\"}"}]`, "")})
	cfg := trialConfig(true)
	cfg.AnthropicTier.BaseURL = stub.srv.URL
	c := ClaudeClient(cfg, ClientRequest{MaxTokens: 8000, Logger: quiet})
	msg, err := c.Chat(context.Background(), []Message{Text("system", "s"), Text("user", "u")}, nil, ResponseFormatJSON)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, msg.ContentString(), `{"a":"b"}`)
	reqs := stub.requests()
	eq(t, len(reqs), 1)
	body := string(reqs[0].body)
	for _, banned := range []string{`"temperature"`, `"top_p"`, `"top_k"`, `"tools"`} {
		if strings.Contains(body, banned) {
			t.Fatalf("%s sent: %s", banned, body)
		}
	}
}
