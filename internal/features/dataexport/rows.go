package dataexport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/platform/csvsafe"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/store/dataexportdb"

	"github.com/google/uuid"
)

// row is ExportRow: one CSV line and one JSON object. Fields are in the
// Swift struct's declaration order; nil optionals are absent from the JSON
// (synthesized encodeIfPresent).
type row struct {
	header string
	csv    string
	fields []jsonField
}

type jsonField struct {
	key string
	raw string // encoded JSON value
}

// iso8601 is ISO8601DateFormatter's default output (and JSONEncoder's
// .iso8601): UTC, whole seconds.
func iso8601(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// swiftDescription is Swift's `"\(double)"`.
func swiftDescription(f float64) string { return marketdata.SwiftDoubleString(f) }

// jsonNumber is JSONEncoder's spelling of a Double: the description without
// a trailing ".0".
func jsonNumber(f float64) string { return strings.TrimSuffix(swiftDescription(f), ".0") }

// jsonString is JSONEncoder's string escaping: quotes, backslash, slash
// (no .withoutEscapingSlashes), the short control escapes, and \u00XX for
// the remaining control characters. Everything else is written as UTF-8.
func jsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '/':
			b.WriteString(`\/`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func str(key, v string) jsonField { return jsonField{key, jsonString(v)} }

func optStr(fs []jsonField, key string, v *string) []jsonField {
	if v != nil {
		return append(fs, str(key, *v))
	}
	return fs
}

func optNum(fs []jsonField, key string, v *float64) []jsonField {
	if v != nil {
		return append(fs, jsonField{key, jsonNumber(*v)})
	}
	return fs
}

func optDate(fs []jsonField, key string, v *time.Time) []jsonField {
	if v != nil {
		return append(fs, str(key, iso8601(*v)))
	}
	return fs
}

// quoted wraps a CSV cell in double quotes, as the Swift string
// interpolations did (no escaping beyond what the caller applied).
func quoted(s string) string { return `"` + s + `"` }

// csvLine joins quoted cells with commas.
func csvLine(cells ...string) string {
	for i, c := range cells {
		cells[i] = quoted(c)
	}
	return strings.Join(cells, ",")
}

// quoteEscaped is `.replacingOccurrences(of: "\"", with: "\"\"")`.
func quoteEscaped(s string) string { return strings.ReplaceAll(s, `"`, `""`) }

// textCell is the CSV cell of text that a user typed or another system sent:
// it can't run as a formula.
func textCell(s string) string { return quoteEscaped(csvsafe.EscapeFormulaCell(s)) }

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func idString(id uuid.UUID) string { return apijson.FormatUUID(id) }

// portfolioRow is PortfolioExportRow.
func portfolioRow(s *dataexportdb.StocksForExportRow) row {
	return row{
		header: "id,symbol,shares,buyPrice,buyDate,notes,category,portfolioListId,createdAt",
		csv: quoted(idString(s.ID)) + "," + quoted(textCell(s.Symbol)) + "," + swiftDescription(s.Shares) + "," +
			swiftDescription(s.BuyPrice) + "," + csvLine(iso8601(s.BuyDate), textCell(deref(s.Notes)), textCell(s.Category),
			idString(s.PortfolioListID), iso8601(s.CreatedAt)),
		fields: optStr([]jsonField{
			str("id", idString(s.ID)),
			str("symbol", s.Symbol),
			{"shares", jsonNumber(s.Shares)},
			{"buyPrice", jsonNumber(s.BuyPrice)},
			str("buyDate", iso8601(s.BuyDate)),
		}, "notes", s.Notes),
	}.with(
		str("category", s.Category),
		str("portfolioListId", idString(s.PortfolioListID)),
		str("createdAt", iso8601(s.CreatedAt)),
	)
}

func (r row) with(fs ...jsonField) row {
	r.fields = append(r.fields, fs...)
	return r
}

func optDescription(v *float64) string {
	if v == nil {
		return ""
	}
	return swiftDescription(*v)
}

// transactionRow is TransactionExportRow.
func transactionRow(t *dataexportdb.TransactionsForExportRow) row {
	settle := ""
	if t.SettleDate != nil {
		settle = iso8601(*t.SettleDate)
	}
	fs := []jsonField{
		str("id", idString(t.ID)),
		str("accountId", idString(t.AccountID)),
		str("instrumentId", idString(t.InstrumentID)),
	}
	fs = optStr(fs, "externalId", t.ExternalID)
	fs = append(fs, str("type", t.Type))
	fs = optNum(fs, "quantity", t.Quantity)
	fs = optNum(fs, "price", t.Price)
	fs = append(fs, str("currency", t.Currency), str("tradeDate", iso8601(t.TradeDate)))
	fs = optDate(fs, "settleDate", t.SettleDate)
	fs = optNum(fs, "fees", t.Fees)
	return row{
		header: "id,accountId,instrumentId,externalId,type,quantity,price,currency,tradeDate,settleDate,fees",
		csv: csvLine(idString(t.ID), idString(t.AccountID), idString(t.InstrumentID), textCell(deref(t.ExternalID)), textCell(t.Type),
			optDescription(t.Quantity), optDescription(t.Price), textCell(t.Currency), iso8601(t.TradeDate), settle, optDescription(t.Fees)),
		fields: fs,
	}
}

// watchlistRow is WatchlistExportRow.
func watchlistRow(w dataexportdb.WatchlistItemsForExportRow) row {
	lastRev, nextRev := "", ""
	if w.LastReviewedAt != nil {
		lastRev = iso8601(*w.LastReviewedAt)
	}
	if w.NextReviewAt != nil {
		nextRev = iso8601(*w.NextReviewAt)
	}
	fs := []jsonField{str("id", idString(w.ID)), str("symbol", w.Symbol)}
	fs = optStr(fs, "note", w.Note)
	fs = append(fs, str("status", w.Status), str("watchlistListId", idString(w.WatchlistListID)))
	fs = optDate(fs, "lastReviewedAt", w.LastReviewedAt)
	fs = optDate(fs, "nextReviewAt", w.NextReviewAt)
	fs = append(fs, str("createdAt", iso8601(w.CreatedAt)))
	return row{
		header: "id,symbol,note,status,watchlistListId,lastReviewedAt,nextReviewAt,createdAt",
		csv: csvLine(idString(w.ID), textCell(w.Symbol), textCell(deref(w.Note)), textCell(w.Status), idString(w.WatchlistListID),
			lastRev, nextRev, iso8601(w.CreatedAt)),
		fields: fs,
	}
}

// insightRow is InsightExportRow.
func insightRow(n dataexportdb.ResearchNotesForExportRow) row {
	fs := []jsonField{str("id", idString(n.ID)), str("symbol", n.Symbol)}
	fs = optStr(fs, "title", n.Title)
	fs = append(fs, str("thesis", n.Thesis))
	fs = optStr(fs, "risks", n.Risks)
	fs = optStr(fs, "catalysts", n.Catalysts)
	fs = optStr(fs, "referenceLinks", n.ReferenceLinks)
	fs = append(fs, str("createdAt", iso8601(n.CreatedAt)))
	return row{
		header: "id,symbol,title,thesis,risks,catalysts,referenceLinks,createdAt",
		csv: csvLine(idString(n.ID), textCell(n.Symbol), textCell(deref(n.Title)), textCell(n.Thesis),
			textCell(deref(n.Risks)), textCell(deref(n.Catalysts)), textCell(deref(n.ReferenceLinks)),
			iso8601(n.CreatedAt)),
		fields: fs,
	}
}

// manifestRow is ExportAllManifestRow.
func manifestRow(portfolio, transactions, watchlist, insights int) row {
	p, t, w, i := strconv.Itoa(portfolio), strconv.Itoa(transactions), strconv.Itoa(watchlist), strconv.Itoa(insights)
	return row{
		header: "portfolioCount,transactionCount,watchlistCount,insightsCount",
		csv:    p + "," + t + "," + w + "," + i,
		fields: []jsonField{{"portfolioCount", p}, {"transactionCount", t}, {"watchlistCount", w}, {"insightsCount", i}},
	}
}

// filters are the parsed ExportFilters.
type filters struct {
	portfolioListID *uuid.UUID
	start, end      *time.Time
}

// errUnknownExportType makes an export of a kind without a case in exportRows
// fail instead of writing another kind's file.
var errUnknownExportType = errors.New("unknown export type")

// exportRows is ExportService.getExportRows.
func exportRows(ctx context.Context, q *dataexportdb.Queries, kind string, userID uuid.UUID, f filters) ([]row, error) {
	switch kind {
	case "portfolio":
		return portfolioRows(ctx, q, userID, f)
	case "transactions":
		return transactionRows(ctx, q, userID, f)
	case "watchlist":
		return watchlistRows(ctx, q, userID)
	case "insights":
		return insightRows(ctx, q, userID)
	case "onboardingAnswers":
		return onboardingAnswersRows(ctx, q, userID)
	case "financialGoals":
		return financialGoalRows(ctx, q, userID)
	case "goalContributions":
		return goalContributionRows(ctx, q, userID)
	case "moneyPlan":
		return moneyPlanRows(ctx, q, userID)
	case "all":
		return manifestRows(ctx, q, userID, f)
	}
	return nil, fmt.Errorf("%w: %q", errUnknownExportType, kind)
}

// manifestRows is .all: a placeholder manifest of counts.
func manifestRows(ctx context.Context, q *dataexportdb.Queries, userID uuid.UUID, f filters) ([]row, error) {
	p, err := portfolioRows(ctx, q, userID, f)
	if err != nil {
		return nil, err
	}
	t, err := transactionRows(ctx, q, userID, f)
	if err != nil {
		return nil, err
	}
	w, err := watchlistRows(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	i, err := insightRows(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	return []row{manifestRow(len(p), len(t), len(w), len(i))}, nil
}

func portfolioRows(ctx context.Context, q *dataexportdb.Queries, userID uuid.UUID, f filters) ([]row, error) {
	stocks, err := q.StocksForExport(ctx, dataexportdb.StocksForExportParams{UserID: userID, PortfolioListID: f.portfolioListID})
	if err != nil {
		return nil, err
	}
	out := make([]row, len(stocks))
	for i := range stocks {
		out[i] = portfolioRow(&stocks[i])
	}
	return out, nil
}

// transactionRows is ExportService.getTransactionRows: pilot accounts trade
// simulated cash and are left out.
func transactionRows(ctx context.Context, q *dataexportdb.Queries, userID uuid.UUID, f filters) ([]row, error) {
	accounts, err := q.ExportAccountIDs(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return nil, nil
	}
	txs, err := q.TransactionsForExport(ctx, dataexportdb.TransactionsForExportParams{AccountIds: accounts, StartDate: f.start, EndDate: f.end})
	if err != nil {
		return nil, err
	}
	out := make([]row, len(txs))
	for i := range txs {
		out[i] = transactionRow(&txs[i])
	}
	return out, nil
}

func watchlistRows(ctx context.Context, q *dataexportdb.Queries, userID uuid.UUID) ([]row, error) {
	items, err := q.WatchlistItemsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]row, len(items))
	for i, w := range items {
		out[i] = watchlistRow(w)
	}
	return out, nil
}

func insightRows(ctx context.Context, q *dataexportdb.Queries, userID uuid.UUID) ([]row, error) {
	notes, err := q.ResearchNotesForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]row, len(notes))
	for i, n := range notes {
		out[i] = insightRow(n)
	}
	return out, nil
}

// onboardingAnswersRow is the user's first-run questionnaire answers: at most
// one row. Lists are joined with ";" in the CSV and are arrays in the JSON.
func onboardingAnswersRow(a *dataexportdb.OnboardingAnswersForExportRow) row {
	list := func(key string, vs []string) jsonField {
		parts := make([]string, len(vs))
		for i, v := range vs {
			parts[i] = jsonString(v)
		}
		return jsonField{key, "[" + strings.Join(parts, ",") + "]"}
	}
	fs := optStr(nil, "goal", a.Goal)
	fs = append(fs,
		list("painPoints", a.PainPoints), list("holdingsPreference", a.HoldingsPreference),
		list("spendingPreference", a.SpendingPreference),
		str("createdAt", iso8601(a.CreatedAt)), str("updatedAt", iso8601(a.UpdatedAt)))
	return row{
		header: "goal,painPoints,holdingsPreference,spendingPreference,createdAt,updatedAt",
		csv: csvLine(textCell(deref(a.Goal)), textCell(strings.Join(a.PainPoints, ";")), textCell(strings.Join(a.HoldingsPreference, ";")),
			textCell(strings.Join(a.SpendingPreference, ";")), iso8601(a.CreatedAt), iso8601(a.UpdatedAt)),
		fields: fs,
	}
}

func onboardingAnswersRows(ctx context.Context, q *dataexportdb.Queries, userID uuid.UUID) ([]row, error) {
	answers, err := q.OnboardingAnswersForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]row, len(answers))
	for i := range answers {
		out[i] = onboardingAnswersRow(&answers[i])
	}
	return out, nil
}

// column is one value of the goal and money plan exports: its CSV cell and its
// encoded JSON value. The zero value is a field the record does not have, an
// empty cell that is absent from the JSON.
type column struct {
	csv, raw string
}

// textColumn is text the user typed or chose. Only the CSV cell is guarded
// against running as a formula; the JSON keeps the text as stored.
func textColumn(v string) column {
	return column{textCell(v), jsonString(v)}
}

// plainColumn is text the server makes: ids, record names, months.
func plainColumn(v string) column { return column{v, jsonString(v)} }

func numColumn(v float64) column { return column{swiftDescription(v), jsonNumber(v)} }

func intColumn(v int) column { return column{strconv.Itoa(v), strconv.Itoa(v)} }

func boolColumn(v bool) column { return column{strconv.FormatBool(v), strconv.FormatBool(v)} }

func timeColumn(t time.Time) column { return plainColumn(iso8601(t)) }

func optNumColumn(v *float64) column {
	if v == nil {
		return column{}
	}
	return numColumn(*v)
}

func optTextColumn(v *string) column {
	if v == nil {
		return column{}
	}
	return textColumn(*v)
}

func optTimeColumn(t *time.Time) column {
	if t == nil {
		return column{}
	}
	return timeColumn(*t)
}

// monthString is a month of the money plan as the API writes it: "2027-01".
func monthString(t time.Time) string { return t.UTC().Format("2006-01") }

// columnsRow builds a row from one column per name, in the header's order.
func columnsRow(names []string, columns map[string]column) row {
	cells := make([]string, len(names))
	fs := make([]jsonField, 0, len(columns))
	for i, name := range names {
		c := columns[name]
		cells[i] = c.csv
		if c.raw != "" {
			fs = append(fs, jsonField{name, c.raw})
		}
	}
	return row{header: strings.Join(names, ","), csv: csvLine(cells...), fields: fs}
}

var financialGoalColumns = []string{
	"id", "name", "kind", "status", "targetAmount", "baseCurrency", "targetDate", "startingCapital",
	"monthlyContribution", "expectedAnnualReturn", "inflationAssumption", "annualContributionGrowth",
	"debtAnnualRate", "debtMinimumPayment", "debtBalance", "debtBalanceAt", "goalType", "riskProfile",
	"createdAt", "updatedAt",
}

// financialGoalRows is every goal of the user, whatever its status, as stored:
// a debt's balance is the one entered, with its date.
func financialGoalRows(ctx context.Context, q *dataexportdb.Queries, userID uuid.UUID) ([]row, error) {
	goals, err := q.FinancialGoalsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]row, len(goals))
	for i := range goals {
		g := &goals[i]
		out[i] = columnsRow(financialGoalColumns, map[string]column{
			"id":                       plainColumn(idString(g.ID)),
			"name":                     textColumn(g.Name),
			"kind":                     textColumn(g.Kind),
			"status":                   textColumn(g.Status),
			"targetAmount":             numColumn(g.TargetAmount),
			"baseCurrency":             textColumn(g.BaseCurrency),
			"targetDate":               timeColumn(g.TargetDate),
			"startingCapital":          numColumn(g.StartingCapital),
			"monthlyContribution":      numColumn(g.MonthlyContribution),
			"expectedAnnualReturn":     numColumn(g.ExpectedAnnualReturn),
			"inflationAssumption":      numColumn(g.InflationAssumption),
			"annualContributionGrowth": numColumn(g.AnnualContributionGrowth),
			"debtAnnualRate":           optNumColumn(g.DebtAnnualRate),
			"debtMinimumPayment":       optNumColumn(g.DebtMinimumPayment),
			"debtBalance":              optNumColumn(g.DebtBalance),
			"debtBalanceAt":            optTimeColumn(g.DebtBalanceAt),
			"goalType":                 textColumn(g.GoalType),
			"riskProfile":              textColumn(g.RiskProfile),
			"createdAt":                optTimeColumn(g.CreatedAt),
			"updatedAt":                optTimeColumn(g.UpdatedAt),
		})
	}
	return out, nil
}

var goalContributionColumns = []string{"id", "goalId", "goalName", "amount", "currency", "occurredAt", "note", "createdAt"}

// goalContributionRows is the money logged to the user's goals, oldest first.
// An amount is in its goal's currency.
func goalContributionRows(ctx context.Context, q *dataexportdb.Queries, userID uuid.UUID) ([]row, error) {
	contributions, err := q.GoalContributionsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]row, len(contributions))
	for i := range contributions {
		c := &contributions[i]
		out[i] = columnsRow(goalContributionColumns, map[string]column{
			"id":         plainColumn(idString(c.ID)),
			"goalId":     plainColumn(idString(c.GoalID)),
			"goalName":   textColumn(c.GoalName),
			"amount":     numColumn(c.Amount),
			"currency":   textColumn(c.BaseCurrency),
			"occurredAt": timeColumn(c.OccurredAt),
			"note":       optTextColumn(c.Note),
			"createdAt":  optTimeColumn(c.CreatedAt),
		})
	}
	return out, nil
}

// moneyPlanColumns is the one header of the three kinds of record in the money
// plan export: settings, yearly_cost and closed_month.
var moneyPlanColumns = []string{
	"record", "currency", "monthlyIncome", "incomeConfirmedAt", "monthlySpending", "guess", "extraPerMonth",
	"fundingOrder", "firstPaymentMonth", "id", "name", "amount", "month", "monthOfYear", "transfersDone",
	"spendingNormal", "yearlyCostsKnown", "unallocated", "closedAt", "createdAt", "updatedAt",
}

// moneyPlanRows is the plan's settings, then its yearly costs by month and
// name, then the closed months in order. monthOfYear is the month of a yearly
// cost, 1 to 12, and month is a closed month like "2027-01".
func moneyPlanRows(ctx context.Context, q *dataexportdb.Queries, userID uuid.UUID) ([]row, error) {
	settings, err := q.MoneyPlanSettingsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	costs, err := q.YearlyCostsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	months, err := q.ClosedPlanMonthsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]row, 0, len(settings)+len(costs)+len(months))
	for i := range settings {
		s := &settings[i]
		out = append(out, columnsRow(moneyPlanColumns, map[string]column{
			"record":            plainColumn("settings"),
			"currency":          textColumn(s.Currency),
			"monthlyIncome":     optNumColumn(s.IncomeMonthly),
			"incomeConfirmedAt": optTimeColumn(s.IncomeConfirmedAt),
			"monthlySpending":   optNumColumn(s.SpendingMonthly),
			"guess":             optNumColumn(s.GuessMonthly),
			"extraPerMonth":     numColumn(s.ExtraMonthly),
			"fundingOrder":      textColumn(s.FundingOrder),
			"firstPaymentMonth": plainColumn(monthString(s.FirstMonth)),
			"createdAt":         timeColumn(s.CreatedAt),
			"updatedAt":         timeColumn(s.UpdatedAt),
		}))
	}
	for i := range costs {
		c := &costs[i]
		out = append(out, columnsRow(moneyPlanColumns, map[string]column{
			"record":      plainColumn("yearly_cost"),
			"id":          plainColumn(idString(c.ID)),
			"name":        textColumn(c.Name),
			"amount":      numColumn(c.Amount),
			"currency":    textColumn(c.Currency),
			"monthOfYear": intColumn(int(c.Month)),
			"createdAt":   timeColumn(c.CreatedAt),
			"updatedAt":   timeColumn(c.UpdatedAt),
		}))
	}
	for i := range months {
		m := &months[i]
		out = append(out, columnsRow(moneyPlanColumns, map[string]column{
			"record":           plainColumn("closed_month"),
			"month":            plainColumn(monthString(m.Month)),
			"transfersDone":    boolColumn(m.TransfersDone),
			"spendingNormal":   boolColumn(m.SpendingNormal),
			"yearlyCostsKnown": boolColumn(m.YearlyCostsKnown),
			"amount":           numColumn(m.Amount),
			"currency":         textColumn(m.Currency),
			"unallocated":      numColumn(m.Unallocated),
			"closedAt":         timeColumn(m.ClosedAt),
		}))
	}
	return out, nil
}

// renderCSV is ExportService.generateCSV: a UTF-8 BOM, the first row's
// header (none when there are no rows), then one line per row, each
// newline-terminated.
func renderCSV(rows []row) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xEF, 0xBB, 0xBF})
	if len(rows) > 0 {
		b.WriteString(rows[0].header + "\n")
	}
	for _, r := range rows {
		b.WriteString(r.csv + "\n")
	}
	return b.Bytes()
}

// renderJSON is ExportService.generateJSON: JSONEncoder with
// [.prettyPrinted, .sortedKeys] — two-space indent, " : " between key and
// value, keys in lexicographic order.
func renderJSON(rows []row) []byte {
	if len(rows) == 0 {
		return []byte(emptyJSONArray)
	}
	var b bytes.Buffer
	b.WriteString("[\n")
	for i, r := range rows {
		fs := append([]jsonField(nil), r.fields...)
		sort.SliceStable(fs, func(a, c int) bool { return fs[a].key < fs[c].key })
		b.WriteString("  {\n")
		for j, f := range fs {
			b.WriteString("    " + jsonString(f.key) + " : " + f.raw)
			if j < len(fs)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		b.WriteString("  }")
		if i < len(rows)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString("]")
	return b.Bytes()
}

// emptyJSONArray is how JSONEncoder pretty-prints an empty top-level array.
const emptyJSONArray = "[\n\n]"
