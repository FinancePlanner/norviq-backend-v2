package receipts

import (
	"context"
	"net/http"
	"strings"

	"norviq-api/internal/apijson"
	"norviq-api/internal/auth"
	"norviq-api/internal/features/expenseimport"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/swiftjson"
	"norviq-api/internal/store/expensesdb"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"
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
	found := h.suggestFromHistory(c.Request().Context(), s.UserID, req.TaxID, req.Merchant)
	return httpx.JSON(c, http.StatusOK, suggestionResponse{Suggestion: found})
}

// draftResponse wraps what a scan read, with a suggestion when it read
// something.
func (h *handlers) draftResponse(ctx context.Context, userID uuid.UUID, d *Draft) DraftResponse {
	if d == nil {
		return DraftResponse{}
	}
	return DraftResponse{Recognized: true, Draft: d, Suggestion: h.suggestFromHistory(ctx, userID, d.TaxID, d.Merchant)}
}

// suggestFromHistory looks at the user's last expenses with the same tax ID,
// then with the same merchant name. A suggestion is a convenience: a failed
// lookup is logged and gives none, so it never fails a scan.
func (h *handlers) suggestFromHistory(ctx context.Context, userID uuid.UUID, taxID, merchant *string) *Suggestion {
	q := expensesdb.New(h.expenses.Pool())
	if taxID != nil {
		if id := normalizeTaxID(*taxID); id != "" {
			rows, err := q.ReceiptHistoryByTaxID(ctx, expensesdb.ReceiptHistoryByTaxIDParams{UserID: userID, TaxID: id})
			if err != nil {
				h.d.Logger.Warn("receipt_suggestion_lookup_failed", "by", "tax_id", "error", err)
				return nil
			}
			if len(rows) > 0 {
				return mostCommon(rows)
			}
		}
	}
	if merchant != nil {
		if name := strings.TrimSpace(*merchant); name != "" {
			rows, err := q.ReceiptHistoryByMerchant(ctx, expensesdb.ReceiptHistoryByMerchantParams{UserID: userID, Merchant: name})
			if err != nil {
				h.d.Logger.Warn("receipt_suggestion_lookup_failed", "by", "merchant", "error", err)
				return nil
			}
			history := make([]expensesdb.ReceiptHistoryByTaxIDRow, len(rows))
			for i, r := range rows {
				history[i] = expensesdb.ReceiptHistoryByTaxIDRow(r)
			}
			return mostCommon(history)
		}
	}
	return nil
}

// mostCommon picks the pillar and category seen most often. Rows come newest
// first, so on a tie the pair with the newest expense was met first and stays.
func mostCommon(rows []expensesdb.ReceiptHistoryByTaxIDRow) *Suggestion {
	type pair struct {
		pillar   string
		category uuid.UUID // zero without a category
	}
	key := func(r expensesdb.ReceiptHistoryByTaxIDRow) pair {
		p := pair{pillar: r.Pillar}
		// An old row may hold a legacy spelling; the API always shows the
		// canonical one.
		if canonical, ok := expenseimport.CanonicalPillar(r.Pillar); ok {
			p.pillar = canonical
		}
		if r.CategoryID != nil {
			p.category = *r.CategoryID
		}
		return p
	}
	counts := map[pair]int{}
	for _, r := range rows {
		counts[key(r)]++
	}
	var best *Suggestion
	most := 0
	for _, r := range rows {
		k := key(r)
		if counts[k] <= most {
			continue
		}
		most = counts[k]
		best = &Suggestion{Pillar: k.pillar, CategoryName: r.CategoryName, Basis: BasisHistory}
		if r.CategoryID != nil {
			id := apijson.FormatUUID(*r.CategoryID)
			best.CategoryID = &id
		}
	}
	return best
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
