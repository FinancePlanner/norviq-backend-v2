package receipts

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"norviq-api/internal/apijson"
	"norviq-api/internal/auth"
	"norviq-api/internal/features/expenseimport"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/swiftjson"
	"norviq-api/internal/store/expensesdb"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"
)

const (
	// historyReceipts is how many past receipts have a vote.
	historyReceipts = 10
	// historyTimeout bounds both history queries together.
	historyTimeout = 2 * time.Second
	// maxLookupLength is the longest tax ID or merchant looked up, in characters.
	maxLookupLength = 200
)

// suggestion answers clients that read the receipt themselves. It calls no
// model, so it needs neither Pro nor AI consent.
func (h *handlers) suggestion(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	var req suggestionRequest
	if err := swiftjson.DecodeRequest(c, &req); err != nil {
		return err
	}
	found := h.suggestFromHistory(c.Request().Context(), s.UserID, dropOverlong(req.TaxID), dropOverlong(req.Merchant))
	return httpx.JSON(c, http.StatusOK, suggestionResponse{Suggestion: found})
}

// dropOverlong treats a value that no receipt would carry as not given.
func dropOverlong(s *string) *string {
	if s != nil && utf8.RuneCountInString(*s) > maxLookupLength {
		return nil
	}
	return s
}

// mayReadHistory reports whether the caller may learn about past spending: a
// scoped token needs the read scope, a first-party session does not.
func mayReadHistory(c *echo.Context) bool {
	return auth.CheckScope(c, auth.ScopeExpensesRead) == nil
}

// draftResponse wraps what a scan read, with a suggestion when it read
// something: from the user's history, else the photo model's pillar. The
// model's pillar is also used when the lookup failed, and when the caller may
// not read history.
func (h *handlers) draftResponse(ctx context.Context, userID uuid.UUID, readHistory bool, d *Draft) DraftResponse {
	if d == nil {
		return DraftResponse{}
	}
	var s *Suggestion
	if readHistory {
		s = h.suggestFromHistory(ctx, userID, d.TaxID, d.Merchant)
	}
	if s == nil && d.modelPillar != nil {
		s = &Suggestion{Pillar: *d.modelPillar, Basis: BasisModel}
	}
	return DraftResponse{Recognized: true, Draft: d, Suggestion: s}
}

// suggestFromHistory looks at the user's last receipts with the same tax ID,
// then with the same merchant name. A suggestion is a convenience: a failed
// lookup is logged and gives none, so it never fails a scan.
func (h *handlers) suggestFromHistory(ctx context.Context, userID uuid.UUID, taxID, merchant *string) *Suggestion {
	ctx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	q := expensesdb.New(h.expenses.Pool())
	if taxID != nil {
		if id := normalizeTaxID(*taxID); id != "" {
			rows, err := q.ReceiptHistoryByTaxID(ctx, expensesdb.ReceiptHistoryByTaxIDParams{UserID: userID, TaxID: id})
			if err != nil {
				h.logLookupError("tax_id", err)
				return nil
			}
			if len(rows) > 0 {
				return suggestFromRows(rows)
			}
		}
	}
	if merchant != nil {
		if name := strings.TrimSpace(*merchant); name != "" {
			rows, err := q.ReceiptHistoryByMerchant(ctx, expensesdb.ReceiptHistoryByMerchantParams{UserID: userID, Merchant: name})
			if err != nil {
				h.logLookupError("merchant", err)
				return nil
			}
			history := make([]expensesdb.ReceiptHistoryByTaxIDRow, len(rows))
			for i, r := range rows {
				history[i] = expensesdb.ReceiptHistoryByTaxIDRow(r)
			}
			return suggestFromRows(history)
		}
	}
	return nil
}

// logLookupError stays silent when the client disconnected; a timeout is
// logged.
func (h *handlers) logLookupError(by string, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	h.d.Logger.Warn("receipt_suggestion_lookup_failed", "by", by, "error", err)
}

// suggestFromRows gives each receipt one vote, so a long itemized receipt does
// not outweigh the visits before it. Rows come newest first.
func suggestFromRows(rows []expensesdb.ReceiptHistoryByTaxIDRow) *Suggestion {
	receipts := groupByReceipt(rows)
	if len(receipts) == 0 {
		return nil
	}
	votes := make([]expensesdb.ReceiptHistoryByTaxIDRow, 0, historyReceipts)
	for _, lines := range receipts[:min(len(receipts), historyReceipts)] {
		votes = append(votes, mostCommon(lines))
	}
	winner := mostCommon(votes)
	out := &Suggestion{Pillar: canonicalPillar(winner.Pillar), CategoryName: winner.CategoryName, Basis: BasisHistory}
	if winner.CategoryID != nil {
		id := apijson.FormatUUID(*winner.CategoryID)
		out.CategoryID = &id
	}
	return out
}

// groupByReceipt puts the expenses of one receipt together, keeping the order.
// Clients save each line with the receipt's own day and total; an expense
// without a total is a receipt of its own.
func groupByReceipt(rows []expensesdb.ReceiptHistoryByTaxIDRow) [][]expensesdb.ReceiptHistoryByTaxIDRow {
	type receipt struct {
		day   time.Time
		total string
	}
	var out [][]expensesdb.ReceiptHistoryByTaxIDRow
	index := map[receipt]int{}
	for _, r := range rows {
		key := receipt{day: r.OccurredOn, total: r.Total}
		if i, seen := index[key]; seen && r.Total != "" {
			out[i] = append(out[i], r)
			continue
		}
		index[key] = len(out)
		out = append(out, []expensesdb.ReceiptHistoryByTaxIDRow{r})
	}
	return out
}

// mostCommon returns a row with the pillar and category seen most often. Rows
// come newest first, so on a tie the pair met first, the newest, stays.
func mostCommon(rows []expensesdb.ReceiptHistoryByTaxIDRow) expensesdb.ReceiptHistoryByTaxIDRow {
	type pair struct {
		pillar   string
		category uuid.UUID // zero without a category
	}
	key := func(r expensesdb.ReceiptHistoryByTaxIDRow) pair {
		p := pair{pillar: canonicalPillar(r.Pillar)}
		if r.CategoryID != nil {
			p.category = *r.CategoryID
		}
		return p
	}
	counts := map[pair]int{}
	for _, r := range rows {
		counts[key(r)]++
	}
	var best expensesdb.ReceiptHistoryByTaxIDRow
	most := 0
	for _, r := range rows {
		if n := counts[key(r)]; n > most {
			best, most = r, n
		}
	}
	return best
}

// canonicalPillar is the spelling the API shows; an old row may hold another.
func canonicalPillar(stored string) string {
	if p, ok := expenseimport.CanonicalPillar(stored); ok {
		return p
	}
	return stored
}

// normalizeTaxID makes "PT 500 100 144" and "500100144" the same: upper case,
// only A-Z and 0-9, no leading country code PT. ReceiptHistoryByTaxID does the
// same to the stored value.
func normalizeTaxID(s string) string {
	id := strings.Map(func(r rune) rune {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, strings.ToUpper(s))
	return strings.TrimPrefix(id, "PT")
}
