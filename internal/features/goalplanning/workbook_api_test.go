package goalplanning_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/mailer"
	"norviq-api/internal/testutil"

	"github.com/redis/go-redis/v9"
	"github.com/xuri/excelize/v2"
)

const (
	workbookPath      = planPath + "/workbook"
	workbookEmailPath = workbookPath + "/email"
)

// outbox keeps the mail it gets, or refuses it with err.
type outbox struct {
	mu   sync.Mutex
	sent []mailer.Message
	err  error
}

func (o *outbox) Send(_ context.Context, m mailer.Message) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return o.err
	}
	o.sent = append(o.sent, m)
	return nil
}

// countingRedis counts what the limiter counts, without an end to its windows.
type countingRedis struct {
	*testutil.MemRedis
	mu     sync.Mutex
	counts map[string]int64
}

func (r *countingRedis) EvalSha(ctx context.Context, _ string, keys []string, _ ...any) *redis.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counts[keys[0]]++
	cmd := redis.NewCmd(ctx)
	cmd.SetVal(r.counts[keys[0]])
	return cmd
}

// mailedPlanAPI is Sarah's plan, for an address that is confirmed.
func mailedPlanAPI(t *testing.T) (*planAPI, *outbox) {
	t.Helper()
	a, _, _ := sarah(t)
	a.Deps.Limiter.Redis = &countingRedis{MemRedis: testutil.NewMemRedis(), counts: map[string]int64{}}
	a.exec(`UPDATE users SET email_verified_at = now() WHERE id = $1`, a.user)
	return a, &a.box
}

func cells(t *testing.T, content []byte) string {
	t.Helper()
	f, err := excelize.OpenReader(bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	rows, err := f.GetRows(f.GetSheetName(0))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, row := range rows {
		out.WriteString(strings.Join(row, "|") + "\n")
	}
	return out.String()
}

func TestWorkbookDownload(t *testing.T) {
	a, _ := mailedPlanAPI(t)
	_, other := a.env.user("other")
	expectStatus(t, a.Do(http.MethodPost, "/v1/financial-goals", other, by("2028-01-31", savingsBody("Secret boat", 9000, 0))), http.StatusOK, "")

	r := a.Do(http.MethodGet, workbookPath, a.token, nil)
	expectStatus(t, r, http.StatusOK, "")
	for name, want := range map[string]string{
		"Content-Type":        "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"Content-Disposition": `attachment; filename="norviq-goals-2027-01.xlsx"`,
		"Cache-Control":       "private, no-store",
	} {
		if got := r.Header.Get(name); got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	text := cells(t, r.Body)
	for _, want := range []string{"What your goals cost each month", "Japan|€5,000", "€417", "€514", "€694"} {
		if !strings.Contains(text, want) {
			t.Errorf("nothing says %q in\n%s", want, text)
		}
	}
	if strings.Contains(text, "Secret boat") {
		t.Error("the file has the goal of another user")
	}
	r = a.Do(http.MethodGet, workbookPath+"?lang=pt-PT", a.token, nil)
	if text = cells(t, r.Body); !strings.Contains(text, "417 €") || !strings.Contains(text, "Os seus objetivos") {
		t.Errorf("not in Portuguese:\n%s", text)
	}
	expectStatus(t, a.Do(http.MethodGet, workbookPath+"?lang=de", a.token, nil), http.StatusUnprocessableEntity, "lang must be en or pt-PT")
}

// A new user gets a file too: there is nothing in it yet.
func TestWorkbookWithoutAPlan(t *testing.T) {
	a := newPlanAPI(t, "")
	r := a.Do(http.MethodGet, workbookPath, a.token, nil)
	expectStatus(t, r, http.StatusOK, "")
	if text := cells(t, r.Body); !strings.Contains(text, "Your goals") {
		t.Errorf("an empty file:\n%s", text)
	}
}

func TestWorkbookYearlyCostWithoutARate(t *testing.T) {
	a, _ := mailedPlanAPI(t)
	for _, cost := range []map[string]any{
		{"name": "Insurance", "amount": 620, "currency": "EUR", "month": 3},
		{"name": "Flights", "amount": 900, "currency": "USD", "month": 6},
	} {
		if r := a.Do(http.MethodPost, "/v1/yearly-costs", a.token, cost); r.Status > 299 {
			t.Fatalf("yearly cost: %d %s", r.Status, r.Body)
		}
	}
	text := cells(t, a.Do(http.MethodGet, workbookPath, a.token, nil).Body)
	if !strings.Contains(text, "Insurance") || strings.Contains(text, "Flights") || !strings.Contains(text, "an exchange rate is missing: 1.") {
		t.Errorf("the yearly costs are wrong in\n%s", text)
	}
}

func TestWorkbookNeedsItsScope(t *testing.T) {
	a, box := mailedPlanAPI(t)
	expectStatus(t, a.Do(http.MethodGet, workbookPath, "", nil), http.StatusUnauthorized, "")
	expectStatus(t, a.Do(http.MethodGet, workbookPath, a.PersonalToken(a.user, "expenses:read"), nil), http.StatusForbidden, "")
	expectStatus(t, a.Do(http.MethodGet, workbookPath, a.PersonalToken(a.user, "goals:read"), nil), http.StatusOK, "")
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, "", nil), http.StatusUnauthorized, "")
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.PersonalToken(a.user, "goals:read", "goals:write"), nil), http.StatusForbidden, "")
	if len(box.sent) != 0 {
		t.Errorf("sent %d mails", len(box.sent))
	}
}

func TestWorkbookEmail(t *testing.T) {
	a, box := mailedPlanAPI(t)
	var address string
	if err := a.Deps.DB.QueryRow(context.Background(), `SELECT email FROM users WHERE id = $1`, a.user).Scan(&address); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"to": "someone@example.com", "email": "someone@example.com"}
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.token, body), http.StatusNoContent, "")
	a.at(setUpDay.Add(10 * time.Second))
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.token, nil), http.StatusNoContent, "")
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath+"?lang=pt-PT", a.token, nil), http.StatusNoContent, "")
	a.at(setUpDay.Add(2 * time.Minute))
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.token, nil), http.StatusNoContent, "")
	if len(box.sent) != 4 {
		t.Fatalf("sent %d mails", len(box.sent))
	}
	first := box.sent[0]
	if first.To != address || first.HTMLBody != nil {
		t.Errorf("sent to %q", first.To)
	}
	if strings.ContainsAny(first.Subject+first.Body, "€$0123456789") || strings.Contains(first.Body, "Japan") {
		t.Errorf("the mail itself names an amount or a goal: %s\n%s", first.Subject, first.Body)
	}
	if len(first.Attachments) != 1 || first.Attachments[0].Filename != "norviq-goals-2027-01.xlsx" ||
		!strings.Contains(cells(t, first.Attachments[0].Content), "Japan") {
		t.Errorf("attachments %d", len(first.Attachments))
	}
	if box.sent[2].Subject == first.Subject || !strings.Contains(cells(t, box.sent[2].Attachments[0].Content), "Os seus objetivos") {
		t.Error("the Portuguese mail is not in Portuguese")
	}
	// The same key within a minute, so that a double click is one mail.
	keys := [4]string{}
	for i, m := range box.sent {
		keys[i] = m.IdempotencyKey
	}
	if keys[0] == "" || keys[0] != keys[1] || keys[0] == keys[2] || keys[0] == keys[3] {
		t.Errorf("keys %q", keys)
	}
}

func TestWorkbookEmailLimit(t *testing.T) {
	a, box := mailedPlanAPI(t)
	for range 5 {
		expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.token, nil), http.StatusNoContent, "")
	}
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.token, nil), http.StatusTooManyRequests, "")
	expectStatus(t, a.Do(http.MethodGet, workbookPath, a.token, nil), http.StatusOK, "")
	if len(box.sent) != 5 {
		t.Errorf("sent %d mails", len(box.sent))
	}
}

// What was not sent because of the address or the language costs nothing.
func TestWorkbookEmailLimitCountsMails(t *testing.T) {
	a, _ := mailedPlanAPI(t)
	a.exec(`UPDATE users SET email_verified_at = NULL WHERE id = $1`, a.user)
	for range 6 {
		expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.token, nil), http.StatusConflict, "")
		expectStatus(t, a.Do(http.MethodPost, workbookEmailPath+"?lang=fr", a.token, nil), http.StatusUnprocessableEntity, "")
	}
	a.exec(`UPDATE users SET email_verified_at = now() WHERE id = $1`, a.user)
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.token, nil), http.StatusNoContent, "")
}

func TestWorkbookIsNoReport(t *testing.T) {
	a, _ := mailedPlanAPI(t)
	expectStatus(t, a.Do(http.MethodGet, workbookPath, a.token, nil), http.StatusOK, "")
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.token, nil), http.StatusNoContent, "")
	var counted int
	if err := a.Deps.DB.QueryRow(context.Background(), `SELECT count(*) FROM usage_counters WHERE user_id = $1`, a.user).Scan(&counted); err != nil || counted != 0 {
		t.Errorf("counted %d, %v", counted, err)
	}
}

func TestWorkbookConvertsYearlyCosts(t *testing.T) {
	a := newPlanAPI(t, "1.25")
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 800})
	if r := a.Do(http.MethodPost, "/v1/yearly-costs", a.token, map[string]any{"name": "Flights", "amount": 100, "currency": "USD", "month": 6}); r.Status > 299 {
		t.Fatalf("yearly cost: %d %s", r.Status, r.Body)
	}
	text := cells(t, a.Do(http.MethodGet, workbookPath, a.token, nil).Body)
	if !strings.Contains(text, "Flights||6|€80") || !strings.Contains(text, "converted at the latest exchange rate") {
		t.Errorf("not 80 euros in\n%s", text)
	}
}

func TestWorkbookEmailNotSent(t *testing.T) {
	a, box := mailedPlanAPI(t)
	box.err = httpx.Abort(http.StatusServiceUnavailable, "Unable to send email right now.")
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.token, nil), http.StatusServiceUnavailable, "Unable to send email right now.")
	box.err = errors.New("no route to host")
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.token, nil), http.StatusServiceUnavailable, "Unable to send email right now.")
	box.err = mailer.ErrKeyUsed
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.token, nil), http.StatusConflict, "Try again in a minute.")
	box.err = nil
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath+"?lang=fr", a.token, nil), http.StatusUnprocessableEntity, "")
	a.exec(`UPDATE users SET email_verified_at = NULL WHERE id = $1`, a.user)
	expectStatus(t, a.Do(http.MethodPost, workbookEmailPath, a.token, nil), http.StatusConflict, "Confirm your email address first.")
	if len(box.sent) != 0 {
		t.Errorf("sent %d mails", len(box.sent))
	}
}
