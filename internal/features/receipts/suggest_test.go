package receipts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"norviq-api/internal/auth"
	"norviq-api/internal/features/expenses"
	"norviq-api/internal/server"
	"norviq-api/internal/store/expensesdb"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// past is one stored expense the suggestion can learn from.
type past struct {
	pillar, day, taxID, merchant, categoryID string
	total                                    float64 // the receipt's total; 0 stores none
}

// lines repeats one line, as the clients save an itemized receipt: an expense
// for each line, all with the receipt's own metadata.
func lines(n int, p past) []past {
	out := make([]past, n)
	for i := range out {
		out[i] = p
	}
	return out
}

// spend saves past expenses through POST /v1/expenses, as the clients do.
func (e *receiptEnv) spend(token string, rows ...past) {
	e.t.Helper()
	for i, p := range rows {
		meta := map[string]any{"source": SourceQR}
		if p.taxID != "" {
			meta["taxIdentifier"] = p.taxID
		}
		if p.merchant != "" {
			meta["merchant"] = p.merchant
		}
		if p.total != 0 {
			meta["total"] = p.total
		}
		body := map[string]any{
			"title": fmt.Sprintf("Receipt %d", i), "amount": 10, "pillar": p.pillar, "occurredOn": p.day,
			"splitMode": "personal", "userSharePercent": 100, "receiptMetadata": meta,
		}
		if p.categoryID != "" {
			body["categoryId"] = p.categoryID
		}
		if r := e.app.Do(http.MethodPost, "/v1/expenses", token, body); r.Status/100 != 2 {
			e.t.Fatalf("save expense: %d %s", r.Status, r.Body)
		}
	}
}

func (e *receiptEnv) funCategory(token, name string) string {
	e.t.Helper()
	r := e.app.Do(http.MethodPost, "/v1/expenses/categories", token, map[string]any{"name": name, "pillar": "fun"})
	var c struct {
		ID string `json:"id"`
	}
	r.JSON(e.t, &c)
	if r.Status/100 != 2 || c.ID == "" {
		e.t.Fatalf("create category: %d %s", r.Status, r.Body)
	}
	return c.ID
}

// scopedToken mints a personal access token, as a third-party client uses.
func (e *receiptEnv) scopedToken(userID uuid.UUID, scopes ...auth.Scope) string {
	e.t.Helper()
	token := auth.PATPrefix + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := e.app.Deps.DB.Exec(context.Background(), `INSERT INTO personal_access_tokens (id, user_id, name, token_hash, scopes, expires_at, created_at)
		VALUES ($1, $2, 'test', $3, $4, now() + interval '1 day', now())`, uuid.New(), userID, auth.SHA256Hex(token), scopes); err != nil {
		e.t.Fatal(err)
	}
	return token
}

// suggest asks the lookup route; nil means a JSON null in the request.
func (e *receiptEnv) suggest(token string, taxID, merchant any) string {
	e.t.Helper()
	r := e.app.Do(http.MethodPost, "/v1/receipts/suggestion", token, map[string]any{"taxId": taxID, "merchant": merchant})
	if r.Status != http.StatusOK {
		e.t.Fatalf("suggestion: %d %s", r.Status, r.Body)
	}
	return string(r.Body)
}

func expectBody(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestNormalizeTaxID(t *testing.T) {
	for in, want := range map[string]string{
		"PT 500 100 144": "500100144",
		"500100144":      "500100144",
		"pt500.100.144":  "500100144",
		"ES B-1234567":   "ESB1234567",
		"":               "",
		" - ":            "",
	} {
		if got := normalizeTaxID(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// The stored tax IDs are spelled differently on purpose: SQL normalises them
// the way normalizeTaxID does.
func TestSuggestionByTaxID(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	eatingOut := e.funCategory(token, "Eating out")
	e.spend(
		token,
		past{pillar: "fun", day: "2026-09-01", taxID: "500100144", categoryID: eatingOut},
		past{pillar: "fun", day: "2026-09-02", taxID: "PT 500 100 144", categoryID: eatingOut},
		past{pillar: "fundamentals", day: "2026-09-03", taxID: "pt500.100.144"},
	)
	want := fmt.Sprintf(`{"suggestion":{"pillar":"fun","categoryId":%q,"categoryName":"Eating out","basis":"history"}}`, eatingOut)
	expectBody(t, e.suggest(token, "500100144", nil), want)
	expectBody(t, e.suggest(token, "PT 500.100.144", nil), want)
}

// The older expense is saved last, so the day decides and not the save order.
func TestSuggestionTieGoesToNewest(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	e.spend(
		token,
		past{pillar: "futureYou", day: "2026-09-02", taxID: "500100144"},
		past{pillar: "fun", day: "2026-09-01", taxID: "500100144"},
	)
	expectBody(t, e.suggest(token, "500100144", nil), `{"suggestion":{"pillar":"futureYou","basis":"history"}}`)
}

// An old row can lack created_at; it is not newer than the rows that have one.
func TestSuggestionTieIgnoresMissingSaveTime(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	e.spend(
		token,
		past{pillar: "futureYou", day: "2026-09-01", taxID: "500100144"},
		past{pillar: "fun", day: "2026-09-01", taxID: "500100144"},
	)
	if _, err := e.app.Deps.DB.Exec(context.Background(), `UPDATE expenses SET created_at = NULL WHERE pillar = 'futureYou'`); err != nil {
		t.Fatal(err)
	}
	expectBody(t, e.suggest(token, "500100144", nil), `{"suggestion":{"pillar":"fun","basis":"history"}}`)
}

// The same pillar with two categories is two pairs, not one.
func TestSuggestionCountsPillarAndCategoryTogether(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	eatingOut, travel := e.funCategory(token, "Eating out"), e.funCategory(token, "Travel")
	e.spend(
		token,
		past{pillar: "fundamentals", day: "2026-09-01", taxID: "500100144"},
		past{pillar: "fundamentals", day: "2026-09-02", taxID: "500100144"},
		past{pillar: "fun", day: "2026-09-03", taxID: "500100144", categoryID: eatingOut},
		past{pillar: "fun", day: "2026-09-04", taxID: "500100144", categoryID: travel},
	)
	expectBody(t, e.suggest(token, "500100144", nil), `{"suggestion":{"pillar":"fundamentals","basis":"history"}}`)
}

// Two spellings of one stored pillar are one pillar, shown the way the rest of
// the API shows it.
func TestSuggestionUsesCanonicalPillar(t *testing.T) {
	got := suggestFromRows([]expensesdb.ReceiptHistoryByTaxIDRow{{Pillar: "fun"}, {Pillar: "future-you"}, {Pillar: "futureYou"}})
	if got == nil || got.Pillar != "futureYou" {
		t.Fatalf("%+v", got)
	}
}

// The older receipts share a day or a total, never both, so they stay three.
func TestSuggestionCountsReceiptsNotLines(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	shop := past{taxID: "500100144", merchant: "Pingo Doce"}
	line := func(pillar, day string, total float64) past {
		p := shop
		p.pillar, p.day, p.total = pillar, day, total
		return p
	}
	e.spend(token, line("fun", "2026-09-01", 10), line("fun", "2026-09-01", 20), line("fun", "2026-09-02", 10))
	e.spend(token, lines(12, line("fundamentals", "2026-09-03", 50))...)
	want := `{"suggestion":{"pillar":"fun","basis":"history"}}`
	expectBody(t, e.suggest(token, shop.taxID, nil), want)
	expectBody(t, e.suggest(token, nil, shop.merchant), want)
}

// The fundamentals line is the newest one, and an older receipt agrees with
// it; the newer receipt still votes fun, and wins the tie.
func TestSuggestionReceiptVotesForMostOfItsLines(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	e.spend(
		token,
		past{pillar: "fundamentals", day: "2026-09-01", taxID: "500100144", total: 5},
		past{pillar: "fun", day: "2026-09-02", taxID: "500100144", total: 30},
		past{pillar: "fun", day: "2026-09-02", taxID: "500100144", total: 30},
		past{pillar: "fundamentals", day: "2026-09-02", taxID: "500100144", total: 30},
	)
	expectBody(t, e.suggest(token, "500100144", nil), `{"suggestion":{"pillar":"fun","basis":"history"}}`)
}

func TestSuggestionReceiptTieGoesToItsNewestLine(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	e.spend(
		token,
		past{pillar: "fun", day: "2026-09-01", taxID: "500100144", total: 30},
		past{pillar: "futureYou", day: "2026-09-01", taxID: "500100144", total: 30},
	)
	expectBody(t, e.suggest(token, "500100144", nil), `{"suggestion":{"pillar":"futureYou","basis":"history"}}`)
}

// Ten receipts split 5 to 5 and the newest is fundamentals. The eleventh, the
// oldest, would make it 6 to 5 for fun.
func TestSuggestionUsesLastTenReceipts(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	oldestFirst := []string{
		"fun",
		"fun", "fun", "fundamentals", "fundamentals", "fundamentals",
		"fundamentals", "fun", "fun", "fun", "fundamentals",
	}
	for i, pillar := range oldestFirst {
		e.spend(token, lines(2, past{pillar: pillar, day: fmt.Sprintf("2026-09-%02d", i+1), taxID: "500100144", total: 10})...)
	}
	expectBody(t, e.suggest(token, "500100144", nil), `{"suggestion":{"pillar":"fundamentals","basis":"history"}}`)
}

// Two expenses without a total on one day are two votes; the four lines of the
// newer receipt are one.
func TestSuggestionWithoutTotalCountsSeparately(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	e.spend(token, lines(2, past{pillar: "fun", day: "2026-09-01", taxID: "500100144"})...)
	e.spend(token, lines(4, past{pillar: "fundamentals", day: "2026-09-02", taxID: "500100144", total: 50})...)
	expectBody(t, e.suggest(token, "500100144", nil), `{"suggestion":{"pillar":"fun","basis":"history"}}`)
}

func TestSuggestionFallsBackToMerchant(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	e.spend(
		token,
		past{pillar: "fundamentals", day: "2026-09-01", taxID: "500100144", merchant: "Pingo Doce"},
		past{pillar: "fun", day: "2026-09-02", taxID: "999999990", merchant: "Cinema"},
	)
	want := `{"suggestion":{"pillar":"fundamentals","basis":"history"}}`
	expectBody(t, e.suggest(token, "111111111", " pingo doce "), want)
	expectBody(t, e.suggest(token, nil, " pingo doce "), want)
	// A tax ID that matches wins over the merchant name.
	expectBody(t, e.suggest(token, "999999990", "Pingo Doce"), `{"suggestion":{"pillar":"fun","basis":"history"}}`)
}

// PostgreSQL lowers the accented letters, which depends on the server's locale.
func TestSuggestionMatchesAccentedMerchant(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	e.spend(token, past{pillar: "fun", day: "2026-09-01", merchant: "PASTELARIA SÃO JOÃO"})
	expectBody(t, e.suggest(token, nil, "Pastelaria São João"), `{"suggestion":{"pillar":"fun","basis":"history"}}`)
}

// The outer spaces would be ignored in the lookup, so only the length decides.
// The accented name has more bytes than characters, and characters count.
func TestSuggestionIgnoresOverlongValues(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	e.spend(
		token,
		past{pillar: "fundamentals", day: "2026-09-01", taxID: "500100144"},
		past{pillar: "fun", day: "2026-09-02", merchant: "São João"},
	)
	pad := func(s string, length int) string { return s + strings.Repeat(" ", length-utf8.RuneCountInString(s)) }
	byTaxID, byMerchant := `{"suggestion":{"pillar":"fundamentals","basis":"history"}}`, `{"suggestion":{"pillar":"fun","basis":"history"}}`
	for name, c := range map[string]struct {
		taxID, merchant any
		want            string
	}{
		"tax ID at the limit":                 {pad("500100144", 200), nil, byTaxID},
		"tax ID over it":                      {pad("500100144", 201), nil, `{}`},
		"merchant at the limit":               {nil, pad("São João", 200), byMerchant},
		"merchant over it":                    {nil, pad("São João", 201), `{}`},
		"tax ID over it, merchant still used": {pad("500100144", 201), "São João", byMerchant},
	} {
		t.Run(name, func(t *testing.T) { expectBody(t, e.suggest(token, c.taxID, c.merchant), c.want) })
	}
}

// A blank tax ID or merchant matches nothing, not every expense without one.
func TestSuggestionNeedsATaxIDOrMerchant(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	e.spend(token, past{pillar: "fun", day: "2026-09-01"}, past{pillar: "fun", day: "2026-09-02", taxID: "-", merchant: " "})
	expectBody(t, e.suggest(token, nil, nil), `{}`)
	expectBody(t, e.suggest(token, " ", "  "), `{}`)
}

func TestSuggestionNeverCrossesUsers(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	e.spend(e.user(false), past{pillar: "fun", day: "2026-09-01", taxID: "500100144", merchant: "Pingo Doce"})
	expectBody(t, e.suggest(e.user(false), "500100144", "Pingo Doce"), `{}`)
}

func TestSuggestionDeletedCategory(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	eatingOut := e.funCategory(token, "Eating out")
	e.spend(token, past{pillar: "fun", day: "2026-09-01", taxID: "500100144", categoryID: eatingOut})
	if r := e.app.Do(http.MethodDelete, "/v1/expenses/categories/"+eatingOut, token, nil); r.Status/100 != 2 {
		t.Fatalf("delete category: %d %s", r.Status, r.Body)
	}
	expectBody(t, e.suggest(token, "500100144", nil), `{"suggestion":{"pillar":"fun","basis":"history"}}`)
}

func TestSuggestionIsFree(t *testing.T) {
	e := newReceiptEnv(t, nil, map[string]string{"AI_CONSENT_ENFORCED": "true"})
	expectBody(t, e.suggest(e.user(false), "500100144", nil), `{}`)
	if r := e.app.Do(http.MethodPost, "/v1/receipts/suggestion", "", map[string]any{}); r.Status != http.StatusUnauthorized {
		t.Fatalf("signed out: %d %s", r.Status, r.Body)
	}
}

// A suggestion tells what the user spent before, so a scoped token needs the
// read scope for it. Scanning needs only the write scope.
func TestSuggestionNeedsReadScope(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	userID, session := e.proUser()
	e.spend(session, past{pillar: "fun", day: "2026-09-01", taxID: "500100144"})
	writeOnly := e.scopedToken(userID, auth.ScopeExpensesWrite)
	readOnly := e.scopedToken(userID, auth.ScopeExpensesRead)
	both := e.scopedToken(userID, auth.ScopeExpensesRead, auth.ScopeExpensesWrite)
	lookup := func(t *testing.T, token string) *testutil.Response {
		t.Helper()
		return e.app.Do(http.MethodPost, "/v1/receipts/suggestion", token, map[string]string{"taxId": "500100144"})
	}
	parseQR := func(t *testing.T, token string) DraftResponse {
		t.Helper()
		r := e.app.Do(http.MethodPost, "/v1/receipts/parse-qr", token, map[string]string{"payload": "A:500100144*F:20260902*O:12.30"})
		var resp DraftResponse
		r.JSON(t, &resp)
		if r.Status != http.StatusOK || !resp.Recognized || resp.Draft == nil {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
		return resp
	}
	t.Run("write only, lookup", func(t *testing.T) {
		expectReason(t, lookup(t, writeOnly), http.StatusForbidden, "insufficient_scope: 'expenses:read' required")
	})
	t.Run("read only, lookup", func(t *testing.T) {
		expectReason(t, lookup(t, readOnly), http.StatusForbidden, "insufficient_scope: 'expenses:write' required")
	})
	t.Run("write only, parse-qr", func(t *testing.T) {
		if s := parseQR(t, writeOnly).Suggestion; s != nil {
			t.Fatalf("%+v", s)
		}
	})
	for name, token := range map[string]string{"both scopes": both, "first-party session": session} {
		t.Run(name, func(t *testing.T) {
			expectBody(t, string(lookup(t, token).Body), `{"suggestion":{"pillar":"fun","basis":"history"}}`)
			if s := parseQR(t, token).Suggestion; s == nil || s.Pillar != "fun" || s.Basis != BasisHistory {
				t.Fatalf("%+v", s)
			}
		})
	}
}

// pillarByPhoto reads every photo as Pingo Doce, and judges it fun.
type pillarByPhoto struct{ merchantByPhoto }

func (pillarByPhoto) Extract(context.Context, []byte, string) (*Draft, error) {
	merchant, pillar := "Pingo Doce", "fun"
	return &Draft{Merchant: &merchant, VATLines: []VATLine{}, LineItems: []LineItem{}, Source: SourceOCR, modelPillar: &pillar}, nil
}

// The model's pillar says nothing about past spending, so it needs no read
// scope.
func TestModelPillarNeedsNoReadScope(t *testing.T) {
	e := newReceiptEnv(t, pillarByPhoto{}, nil)
	userID, session := e.proUser()
	e.spend(session, past{pillar: "fundamentals", day: "2026-09-01", merchant: "Pingo Doce"})
	for name, c := range map[string]struct {
		scopes []auth.Scope
		want   Suggestion
	}{
		"write only": {[]auth.Scope{auth.ScopeExpensesWrite}, Suggestion{Pillar: "fun", Basis: BasisModel}},
		"both":       {[]auth.Scope{auth.ScopeExpensesWrite, auth.ScopeExpensesRead}, Suggestion{Pillar: "fundamentals", Basis: BasisHistory}},
	} {
		t.Run(name, func(t *testing.T) {
			r := e.raw("/v1/receipts/ocr", e.scopedToken(userID, c.scopes...), "image/jpeg", jpeg)
			var resp DraftResponse
			r.JSON(t, &resp)
			if r.Status != http.StatusOK || resp.Suggestion == nil || *resp.Suggestion != c.want {
				t.Fatalf("%d %s", r.Status, r.Body)
			}
		})
	}
}

func TestParseQRCarriesSuggestion(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	token := e.user(false)
	e.spend(token, past{pillar: "fundamentals", day: "2026-09-01", taxID: "500100144"})
	parse := func(payload string) DraftResponse {
		t.Helper()
		r := e.app.Do(http.MethodPost, "/v1/receipts/parse-qr", token, map[string]string{"payload": payload})
		var resp DraftResponse
		r.JSON(t, &resp)
		if r.Status != http.StatusOK || !resp.Recognized {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
		if strings.Contains(string(r.Body), "suggestion") != (resp.Suggestion != nil) {
			t.Fatalf("suggestion not omitted: %s", r.Body)
		}
		return resp
	}
	known := parse("A:500100144*B:999999990*C:PT*D:FS*E:N*F:20260902*G:FS 1/1*H:0*N:5.20*O:35.20*Q:abcd*R:1234")
	if s := known.Suggestion; s == nil || s.Pillar != "fundamentals" || s.Basis != "history" {
		t.Fatalf("known merchant: %+v", s)
	}
	// Only the seller's tax ID (A) counts, never the buyer's (B).
	unknown := parse("A:111111111*B:500100144*C:PT*D:FS*E:N*F:20260902*G:FS 1/1*H:0*N:5.20*O:35.20*Q:abcd*R:1234")
	if unknown.Suggestion != nil {
		t.Fatalf("unknown merchant: %+v", unknown.Suggestion)
	}
}

// merchantByPhoto reads the photo's bytes as the merchant's name.
type merchantByPhoto struct{}

func (merchantByPhoto) IsEnabled() bool { return true }
func (merchantByPhoto) Extract(_ context.Context, image []byte, _ string) (*Draft, error) {
	merchant := string(image)
	if merchant == "not a receipt" {
		return nil, nil
	}
	return &Draft{Merchant: &merchant, VATLines: []VATLine{}, LineItems: []LineItem{}, Source: SourceOCR}, nil
}

func TestOCRAndScanCarrySuggestion(t *testing.T) {
	e := newReceiptEnv(t, merchantByPhoto{}, nil)
	token := e.user(true)
	e.spend(
		token,
		past{pillar: "fundamentals", day: "2026-09-01", merchant: "Pingo Doce"},
		past{pillar: "fun", day: "2026-09-02", merchant: "Cinema"},
	)
	r := e.raw("/v1/receipts/ocr", token, "image/jpeg", []byte("Cinema"))
	var one DraftResponse
	r.JSON(t, &one)
	if r.Status != http.StatusOK || one.Suggestion == nil || one.Suggestion.Pillar != "fun" {
		t.Fatalf("ocr: %d %s", r.Status, r.Body)
	}

	body, ct := form(
		t,
		upload{"file", "a.jpg", []byte("Pingo Doce")},
		upload{"file", "b.jpg", []byte("New shop")},
		upload{"file", "c.jpg", []byte("not a receipt")},
		upload{"file", "d.jpg", []byte("Cinema")},
	)
	r = e.raw("/v1/receipts/scan", token, ct, body)
	var batch BatchScanResponse
	r.JSON(t, &batch)
	if r.Status != http.StatusOK || len(batch.Results) != 4 {
		t.Fatalf("scan: %d %s", r.Status, r.Body)
	}
	for i, want := range []string{"fundamentals", "", "", "fun"} {
		got := ""
		if s := batch.Results[i].Suggestion; s != nil {
			got = s.Pillar
		}
		if got != want {
			t.Errorf("result %d: got %q, want %q", i, got, want)
		}
	}
}

// A failed lookup is logged, without the tax ID or merchant, and the scan
// still answers.
func TestSuggestionLookupErrorNeverFailsTheScan(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	userID, token := e.proUser()
	if _, err := e.app.Deps.DB.Exec(context.Background(), `ALTER TABLE expense_categories RENAME TO expense_categories_gone`); err != nil {
		t.Fatal(err)
	}
	r := e.app.Do(http.MethodPost, "/v1/receipts/parse-qr", token, map[string]string{"payload": "A:500100144*F:20260901*O:12.30"})
	var resp DraftResponse
	r.JSON(t, &resp)
	if r.Status != http.StatusOK || !resp.Recognized || resp.Suggestion != nil {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	svc, err := expenses.SharedService(e.app.Deps)
	if err != nil {
		t.Fatal(err)
	}
	taxID, merchant := "500100144", "Pingo Doce"
	for by, taxIDArg := range map[string]*string{"tax_id": &taxID, "merchant": nil} {
		t.Run(by, func(t *testing.T) {
			var logs bytes.Buffer
			h := &handlers{d: &server.Deps{Logger: slog.New(slog.NewJSONHandler(&logs, nil))}, expenses: svc}
			if s := h.suggestFromHistory(context.Background(), userID, taxIDArg, &merchant); s != nil {
				t.Fatalf("%+v", s)
			}
			var line map[string]any
			if err := json.Unmarshal(logs.Bytes(), &line); err != nil {
				t.Fatalf("want one log line, got %s", logs.String())
			}
			if line["msg"] != "receipt_suggestion_lookup_failed" || line["by"] != by ||
				strings.Contains(logs.String(), taxID) || strings.Contains(logs.String(), merchant) {
				t.Fatalf("log: %s", logs.String())
			}
		})
	}
}

// A client that went away is no fault of ours; a lookup that takes too long is.
func TestSuggestionLookupDeadline(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	userID, _ := e.proUser()
	svc, err := expenses.SharedService(e.app.Deps)
	if err != nil {
		t.Fatal(err)
	}
	taxID, merchant := "500100144", "Pingo Doce"
	lookup := func(ctx context.Context, t *testing.T) string {
		t.Helper()
		var logs bytes.Buffer
		h := &handlers{d: &server.Deps{Logger: slog.New(slog.NewJSONHandler(&logs, nil))}, expenses: svc}
		if s := h.suggestFromHistory(ctx, userID, &taxID, &merchant); s != nil {
			t.Fatalf("%+v", s)
		}
		return logs.String()
	}

	// Another transaction holds a table that both queries read, so they wait.
	tx, err := e.app.Deps.DB.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(context.Background(), `LOCK TABLE expense_categories IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	t.Run("client gone", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(100*time.Millisecond, cancel)
		if logs := lookup(ctx, t); logs != "" {
			t.Fatalf("logged: %s", logs)
		}
	})
	t.Run("too slow", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		start := time.Now()
		logs := lookup(ctx, t)
		if took := time.Since(start); took > 6*time.Second {
			t.Fatalf("took %s", took)
		}
		if strings.Count(logs, "receipt_suggestion_lookup_failed") != 1 || strings.Contains(logs, taxID) || strings.Contains(logs, merchant) {
			t.Fatalf("log: %s", logs)
		}
	})
}

// scanPhoto reads a photo with a stub vision model that answers content.
func scanPhoto(t *testing.T, content string, history ...past) (DraftResponse, string) {
	t.Helper()
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
	}))
	t.Cleanup(stub.Close)
	e := newReceiptEnv(t, &VisionOCRProvider{APIKey: "stub-key", BaseURL: stub.URL, Model: "vision-stub", Client: stub.Client()}, nil)
	token := e.user(true)
	e.spend(token, history...)
	r := e.raw("/v1/receipts/ocr", token, "image/jpeg", jpeg)
	var resp DraftResponse
	r.JSON(t, &resp)
	if r.Status != http.StatusOK {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	return resp, string(r.Body)
}

func TestModelPillarUsedWithoutHistory(t *testing.T) {
	_, body := scanPhoto(t, `{"merchant":"New shop","pillar":"fun"}`)
	if !strings.Contains(body, `"suggestion":{"pillar":"fun","basis":"model"}`) || strings.Contains(body, "modelPillar") {
		t.Fatal(body)
	}
}

func TestHistoryBeatsModel(t *testing.T) {
	resp, body := scanPhoto(t, `{"merchant":"Pingo Doce","pillar":"fun"}`,
		past{pillar: "fundamentals", day: "2026-09-01", merchant: "Pingo Doce"})
	if s := resp.Suggestion; s == nil || s.Pillar != "fundamentals" || s.Basis != BasisHistory {
		t.Fatal(body)
	}
}

// A pillar the model got wrong is no pillar; the rest of the receipt stands.
func TestUnknownModelPillarIgnored(t *testing.T) {
	for _, pillar := range []string{`"groceries"`, `"Fun"`, `" fun"`, `7`, `{}`, `null`} {
		t.Run(pillar, func(t *testing.T) {
			resp, body := scanPhoto(t, `{"merchant":"New shop","pillar":`+pillar+`}`)
			if !resp.Recognized || *resp.Draft.Merchant != "New shop" || resp.Suggestion != nil {
				t.Fatal(body)
			}
		})
	}
}

func TestPillarAloneIsNotAReceipt(t *testing.T) {
	_, body := scanPhoto(t, `{"merchant":null,"total":null,"taxId":null,"taxTotal":null,"pillar":"fun","lineItems":[]}`)
	expectBody(t, body, `{"recognized":false}`)
}

// The model is asked for a pillar, and told that it may judge one although it
// must not guess the printed values.
func TestVisionRequestAsksForAPillar(t *testing.T) {
	var sent struct {
		Messages []struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": `{}`}}}})
	}))
	defer stub.Close()
	p := &VisionOCRProvider{APIKey: "stub-key", BaseURL: stub.URL, Model: "vision-stub", Client: stub.Client(), Logger: slog.New(slog.DiscardHandler)}
	if _, err := p.Extract(context.Background(), jpeg, "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	if len(sent.Messages) == 0 || len(sent.Messages[0].Content) == 0 {
		t.Fatalf("no system prompt: %+v", sent)
	}
	system := sent.Messages[0].Content[0].Text
	for _, want := range []string{
		`"pillar": "fundamentals"|"futureYou"|"fun"|null`,
		`"pillar" is the exception to never guessing: choose the best fit from the merchant and the articles, ` +
			`and use null only when neither is legible or the image is not a receipt.`,
	} {
		if !strings.Contains(system, want) {
			t.Errorf("prompt lacks %s", want)
		}
	}
}
