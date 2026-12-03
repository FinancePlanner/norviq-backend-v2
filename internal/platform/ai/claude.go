package ai

import (
	"log/slog"
	"net/http"
	"time"
)

// ClientRequest sizes a plain Claude client.
type ClientRequest struct {
	MaxTokens int
	Timeout   time.Duration
	HTTP      *http.Client
	Logger    *slog.Logger
}

// ClaudeClient is Claude on the Haiku trial key with no server tools: no
// web search, so it reads only what it is sent. It is nil unless the trial is
// on (ANTHROPIC_API_KEY plus ANTHROPIC_FIRST=true); unlike the web-search
// client it does not depend on ANTHROPIC_WEB_SEARCH. The shared trial tier is
// copied, never changed.
func ClaudeClient(cfg ProviderConfig, r ClientRequest) *AnthropicClient {
	t := cfg.AnthropicTier
	if t == nil || !t.IsUsable() {
		return nil
	}
	opts := t.Anthropic
	opts.WebSearch = nil
	return &AnthropicClient{
		APIKey: t.APIKey, Model: t.Model, BaseURL: t.BaseURL, MaxTokens: r.MaxTokens,
		Options: opts, Timeout: r.Timeout, HTTP: r.HTTP, Logger: r.Logger,
	}
}
