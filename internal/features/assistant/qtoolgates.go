package assistant

import (
	"context"
	"strings"

	"norviq-api/internal/platform/entitlements"

	"github.com/google/uuid"
)

const (
	// chartToolEnv switches the AI chart tool on for every eligible turn.
	chartToolEnv = "ASSISTANT_CHART_TOOL_ENABLED"
	// sentimentToolsEnv switches the sentiment tools on for every eligible
	// turn.
	sentimentToolsEnv = "ASSISTANT_SENTIMENT_TOOLS_ENABLED"
	// qChartsAllowlistEnv lists user IDs (comma-separated UUIDs) who get the
	// chart and sentiment tools while their flag is still off.
	qChartsAllowlistEnv = "ASSISTANT_Q_CHARTS_ALLOWLIST"
)

// qToolsAllowed is the gate the chart and sentiment tools share. It denies
// scoped (PAT) sessions, then anything the flag or the user's allowlist entry
// has not opened. It ignores the client context on purpose: the tools read
// only public market data and AI consent is enforced elsewhere. File and
// read-only turns are the callers' to exclude.
//
// It is the whole gate for the sentiment tools. They also run in a
// conversation that a messaging chat reads, and in the chat's own turns,
// because they read only public, stored market sentiment and answer in text.
func (h *handlers) qToolsAllowed(flag bool, userID uuid.UUID, scoped bool) bool {
	return !scoped && (flag || h.qChartsAllowlist[userID])
}

// chartToolAllowed is qToolsAllowed for build_chart, which a messaging chat
// cannot show: it also denies a conversation that such a chat reads. The
// lookup runs last, and a failed one denies.
func (h *handlers) chartToolAllowed(ctx context.Context, userID uuid.UUID, scoped bool, conversationID uuid.UUID) bool {
	if !h.qToolsAllowed(h.chartTool, userID, scoped) {
		return false
	}
	bound, err := h.q.ConversationHasMessagingLink(ctx, &conversationID)
	if err != nil {
		h.d.Logger.Warn("ai_q_tools_link_lookup_failed", "error", err)
		return false
	}
	return !bound
}

// chartsForTurn decides whether this turn is offered build_chart. base is every
// other condition (no file, and chartToolAllowed); only when it holds is the
// user's plan looked up, since charts read market fundamentals, a Pro feature.
// A failed lookup denies.
func (h *handlers) chartsForTurn(ctx context.Context, userID uuid.UUID, base bool) bool {
	if !base {
		return false
	}
	err := h.ent.RequirePremium(ctx, entitlements.FeatureMarketFundamentals, userID)
	if err != nil && !isUpgradeRequired(err) {
		h.d.Logger.Warn("ai_chart_entitlement_lookup_failed", "error", err)
	}
	return err == nil
}

// sentimentHistoryForTurn decides whether this turn's get_symbol_sentiment
// asks for history. offered is whether the turn offers the sentiment tools;
// only then is the user's plan looked up, against the same feature the
// sentiment history route gates on. A failed lookup denies.
func (h *handlers) sentimentHistoryForTurn(ctx context.Context, userID uuid.UUID, offered bool) bool {
	if !offered {
		return false
	}
	err := h.ent.RequirePremium(ctx, entitlements.FeatureAIInsights, userID)
	if err != nil && !isUpgradeRequired(err) {
		h.d.Logger.Warn("ai_sentiment_entitlement_lookup_failed", "error", err)
	}
	return err == nil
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
