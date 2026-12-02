package assistant

import (
	"context"
	"strings"

	"github.com/google/uuid"
)

const (
	// chartToolEnv switches the AI chart tool on for every eligible turn.
	chartToolEnv = "ASSISTANT_CHART_TOOL_ENABLED"
	// sentimentToolsEnv switches the Stocktwits sentiment tools on for every
	// eligible turn.
	sentimentToolsEnv = "ASSISTANT_SENTIMENT_TOOLS_ENABLED"
	// qChartsAllowlistEnv lists user IDs (comma-separated UUIDs) who get the
	// chart and sentiment tools while their flag is still off.
	qChartsAllowlistEnv = "ASSISTANT_Q_CHARTS_ALLOWLIST"
)

// qToolsAllowed decides whether this turn may be offered a Q chart or
// sentiment tool. It has the same session rules as extendedToolsAllowed: a
// first-party session, a client that sends context, and a conversation no
// messaging chat reads, since a later Telegram turn replays this thread. A
// failed lookup denies. Past those, the tool's flag or the user's allowlist
// entry opens it.
func (h *handlers) qToolsAllowed(ctx context.Context, flag bool, userID uuid.UUID, scoped bool, client clientContext, conversationID uuid.UUID) bool {
	if scoped || !client.present {
		return false
	}
	bound, err := h.q.ConversationHasMessagingLink(ctx, &conversationID)
	if err != nil {
		h.d.Logger.Warn("ai_q_tools_link_lookup_failed", "error", err)
		return false
	}
	if bound {
		return false
	}
	return flag || h.qChartsAllowlist[userID]
}

// parseUUIDAllowlist reads a comma-separated list of UUIDs. Blank entries are
// skipped; entries that are not UUIDs are counted, not fatal.
func parseUUIDAllowlist(raw string) (map[uuid.UUID]bool, int) {
	out := map[uuid.UUID]bool{}
	invalid := 0
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := uuid.Parse(part)
		if err != nil {
			invalid++
			continue
		}
		out[id] = true
	}
	return out, invalid
}
