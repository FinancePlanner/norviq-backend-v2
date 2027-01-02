package goalplanning

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// The money plan as a spreadsheet with live formulas: the user changes an input
// and sees what it does, without Norviq. Each formula is written beside the
// result it has for this plan. The sheet pays the goal with the nearest date
// first, and takes the monthly amount of a debt, an invested goal and a goal
// with interest as given, because it calculates no interest.

type workbookLanguage string

const (
	workbookEnglish    workbookLanguage = "en"
	workbookPortuguese workbookLanguage = "pt-PT"
)

func parseWorkbookLanguage(s string) (workbookLanguage, bool) {
	language := workbookLanguage(s)
	return language, language == workbookEnglish || language == workbookPortuguese
}

// workbookInput is everything in the sheet that is not calculated. Amounts are
// in one currency, and nil when they are not known.
type workbookInput struct {
	currency                    string // "" shows numbers only
	months                      int    // that income and spending cover
	income, spending            *float64
	guess, extra                *float64
	takeHome, fundamentals, fun *float64
	first                       calendarMonth
	costs                       []yearlyCost
	goals                       []workbookGoal
	notes                       []string
}

type workbookGoal struct {
	name         string
	price, saved float64
	month        calendarMonth
	fixed        *float64 // what it takes each month, when saving up for it is not all
}

// planWorkbook is the plan as a file. costs are its yearly costs in the plan's
// currency, without the costsLeftOut that have no exchange rate.
func planWorkbook(p *Plan, costs []yearlyCost, costsLeftOut int, language workbookLanguage) ([]byte, error) {
	t := workbookTexts[language]
	in := workbookInput{currency: p.Currency, months: 12, guess: p.RealNumber.Guess, costs: costs}
	in.first, _ = parseMonth(p.OpenMonth)
	if p.ExtraPerMonth != 0 {
		in.extra = &p.ExtraPerMonth
	}

	real := &p.RealNumber
	if used := len(real.MonthsUsed); used > 0 && real.SpendingSource != nil && *real.SpendingSource == sourceRecorded {
		in.months = used
	}
	months := float64(in.months)
	if real.MonthlyIncome != nil {
		income := *real.MonthlyIncome * months
		in.income = &income
		if real.Amount != nil {
			// With the yearly costs that are not in the spending.
			spending := (*real.MonthlyIncome - *real.Amount) * months
			in.spending = &spending
		}
	}
	// Without an income the cell of the spending is empty, and there is nothing to say about it.
	if used := len(real.MonthsUsed); in.spending != nil && in.months == used {
		if used < 12 {
			in.notes = append(in.notes, fmt.Sprintf(t.monthsUsed, used))
		}
		if extra := real.YearlyCostsNotInSpending; extra != nil && *extra >= enoughNoise {
			in.notes = append(in.notes, t.costsAdded)
		}
	}
	if m := p.TypicalMonth; m != nil {
		fundamentals := m.Fundamentals + m.Other
		in.takeHome, in.fundamentals, in.fun = &m.TakeHome, &fundamentals, &m.Fun
		if m.Other != 0 {
			in.notes = append(in.notes, t.otherPillars)
		}
	}

	for i := range p.Goals {
		g := &p.Goals[i]
		row := workbookGoal{name: g.Name, price: g.TargetAmountInPlanCurrency, saved: g.SavedAtMonthStart}
		row.month, _ = parseMonth(g.TargetMonth)
		switch {
		case g.Complete:
			row.saved = row.price
		case g.fixed:
			row.fixed = &g.MonthlyNeed
		}
		in.goals = append(in.goals, row)
	}

	if p.Approximate {
		in.notes = append(in.notes, t.converted)
	}
	if len(p.LeftOut) > 0 {
		names := make([]string, len(p.LeftOut))
		for i, g := range p.LeftOut {
			names[i] = g.Name
		}
		in.notes = append(in.notes, t.goalsLeftOut+" "+t.list(names)+".")
	}
	if costsLeftOut > 0 {
		in.notes = append(in.notes, fmt.Sprintf(t.costsLeftOut, costsLeftOut))
	}
	if p.FundingOrder != string(nearestFirst) {
		in.notes = append(in.notes, t.sideBySide)
	} else if names := in.answeredOtherwise(p, t); len(names) > 0 {
		in.notes = append(in.notes, t.otherAnswer+" "+t.list(names)+".")
	}
	if len(p.Parked) > 0 {
		in.notes = append(in.notes, t.parked)
	}
	return in.file(t)
}

// answeredOtherwise is the goals that are late here and on time in the plan, or
// the other way round. It happens mostly when the money does not cover the fixed
// amounts.
func (in *workbookInput) answeredOtherwise(p *Plan, t *workbookText) []string {
	rows := in.goalFigures()
	have := in.figures(rows).have
	var names []string
	for i := range p.Goals {
		if late := p.Goals[i].Late; late != nil && have != nil && *late != (t.status(&in.goals[i], rows[i], have) == t.late) {
			names = append(names, p.Goals[i].Name)
		}
	}
	return names
}

// list is the first few names, and how many more there are.
func (t *workbookText) list(names []string) string {
	short := make([]string, 0, mostNames+1)
	for i, name := range names {
		if i == mostNames {
			short = append(short, fmt.Sprintf(t.more, len(names)-mostNames))
			break
		}
		short = append(short, shortened(name, nameCharacters))
	}
	return strings.Join(short, ", ")
}

// blankWorkbook is the sheet for someone to fill in, from January of year.
func blankWorkbook(year int, language workbookLanguage) ([]byte, error) {
	in := workbookInput{months: 12, first: monthOf(time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC))}
	return in.file(workbookTexts[language])
}

// TemplateYear is the year in the empty spreadsheets of testdata, which anyone
// can download from the website. To move on to the next year, change it, run
// cmd/goals-template and copy the files to the website.
const TemplateYear = 2027

// BlankWorkbooks is the empty spreadsheet in every language, by file name.
func BlankWorkbooks(year int) (map[string][]byte, error) {
	files := map[string][]byte{}
	for language := range workbookTexts {
		content, err := blankWorkbook(year, language)
		if err != nil {
			return nil, err
		}
		files["goals-template-"+string(language)+".xlsx"] = content
	}
	return files, nil
}

// workbookText is the sheet in one language.
type workbookText struct {
	sheet, title, subtitle                                                      string
	need, have, difference, covered                                             string
	realHead, income, spending, months, left, guess, real, toGuess, extra       string
	typicalHead, takeHome, fundamentals, fun, seemsLeft, gap, listed, unknown   string
	startHead, firstMonth, year, hint                                           string
	costsHead, cost, yearly                                                     string
	goalsHead, goalsNote                                                        string
	goal, price, saved, month, goalYear, fixed, monthly, onTimeHead             string
	onTime, late, done                                                          string
	monthError, yearError, amountError                                          string
	fixedNote, disclaimer                                                       string
	monthsUsed, otherPillars, converted, goalsLeftOut, costsLeftOut, sideBySide string
	parked                                                                      string
	rowsNote, otherAnswer, more, fixedError, costsAdded                         string
	mailSubject, mailBody                                                       string
	signAfter                                                                   bool // the currency comes after the number
}

var workbookTexts = map[workbookLanguage]*workbookText{
	workbookEnglish: {
		sheet: "Goals", title: "What your goals cost each month", subtitle: "Fill in the cream cells. The rest works itself out.",
		need: "Your goals need, a month", have: "You have, a month", difference: "Left after your goals", covered: "Covered",
		realHead: "What you really have", income: "Money in, after tax", spending: "What you spent in the same months",
		months: "How many months that was", left: "Left over", guess: "Your guess, a month", real: "Really left, a month",
		toGuess: "Next to your guess", extra: "Extra you plan to free up, a month",
		typicalHead: "A typical month", takeHome: "Take-home pay", fundamentals: "Fundamentals", fun: "Fun", seemsLeft: "Seems to be left",
		gap: "Yearly and unplanned costs", listed: "Of which listed below", unknown: "Not found yet",
		startHead: "When the plan starts", firstMonth: "First month (1 to 12)", year: "Year",
		hint:      "A goal late or short? Change its price, its date, or the extra money above.",
		costsHead: "Costs that come once a year", cost: "Cost", yearly: "A year",
		goalsHead: "Your goals", goalsNote: "Fixed amounts come first. The rest goes to the goal with the nearest date.",
		goal: "Goal", price: "Price", saved: "Saved so far", month: "Month", goalYear: "Year", fixed: "Fixed amount a month",
		monthly: "A month, on its own", onTimeHead: "On time?", onTime: "On time", late: "Late", done: "Done",
		monthError: "Write a number from 1 to 12.", yearError: "Write a year like 2029.", amountError: "Write an amount, without a minus.",
		fixedError: "Write an amount above 0, or leave it empty for plain savings.",
		fixedNote: "Fixed amount: what an invested goal or savings with interest takes every month, or what you pay on a debt on top of its minimum payment. " +
			"Leave it empty for plain savings. A new price or date does not change it. This sheet counts whole months and no interest, so Norviq can differ a little.",
		costsAdded:   "What you spent includes yearly costs from the list that were not in your recorded spending.",
		rowsNote:     "Only the goals in the table count. A row you add yourself has no formulas.",
		otherAnswer:  "With the figures Norviq put in this file, it has another answer to \"On time?\" for:",
		more:         "and %d more",
		disclaimer:   "General information, not financial advice.",
		monthsUsed:   "Your spending comes from %d of the last 12 months: the ones Norviq could use.",
		otherPillars: "Fundamentals also holds the budget groups you added yourself.",
		converted:    "Amounts in other currencies were converted at the latest exchange rate.",
		goalsLeftOut: "Not in this file, because a market price or an exchange rate is missing or an amount is too large:",
		costsLeftOut: "Yearly costs not in the list, because an exchange rate is missing: %d.",
		sideBySide:   "In Norviq your goals share the money side by side. This sheet pays the nearest date first, so its figures can differ.",
		parked:       "Parked goals are not in this file.",
		mailSubject:  "Your goals as a spreadsheet",
		mailBody: "Hello,\n\nHere is the spreadsheet with your goals that you asked for in Norviq. Change the cream cells to see what " +
			"another price, date or amount does. What you change stays in the file: it does not change your plan in Norviq.\n\n" +
			"You did not ask for it? Then someone else may be signed in to your account. Change your password in the settings.\n\n" +
			"General information, not financial advice.\n\nNorviq\n",
	},
	workbookPortuguese: {
		sheet: "Objetivos", title: "Quanto custam os seus objetivos por mês", subtitle: "Preencha as células creme. O resto calcula-se sozinho.",
		need: "Os objetivos precisam, por mês", have: "Tem, por mês", difference: "Sobra depois dos objetivos", covered: "Coberto",
		realHead: "O que tem mesmo", income: "Dinheiro recebido, após impostos", spending: "O que gastou nos mesmos meses",
		months: "Quantos meses foram", left: "O que sobrou", guess: "O seu palpite, por mês", real: "O que sobra mesmo, por mês",
		toGuess: "Face ao seu palpite", extra: "Dinheiro extra que vai libertar, por mês",
		typicalHead: "Um mês típico", takeHome: "Salário líquido", fundamentals: "Fundamentais", fun: "Lazer", seemsLeft: "Parece sobrar", //nolint:misspell // Portuguese
		gap: "Custos anuais e imprevistos", listed: "Dos quais na lista abaixo", unknown: "Por identificar",
		startHead: "Quando começa o plano", firstMonth: "Primeiro mês (1 a 12)", year: "Ano",
		hint:      "Um objetivo atrasado? Mude o preço, a data ou o dinheiro extra acima.",
		costsHead: "Custos que surgem uma vez por ano", cost: "Custo", yearly: "Por ano",
		goalsHead: "Os seus objetivos", goalsNote: "Primeiro os valores fixos. O resto vai para o objetivo com a data mais próxima.",
		goal: "Objetivo", price: "Preço", saved: "Já poupado", month: "Mês", goalYear: "Ano", fixed: "Valor fixo por mês",
		monthly: "Por mês, sozinho", onTimeHead: "A tempo?", onTime: "A tempo", late: "Atrasado", done: "Concluído",
		monthError: "Escreva um número de 1 a 12.", yearError: "Escreva um ano como 2029.", amountError: "Escreva um valor, sem sinal menos.",
		fixedError:  "Escreva um valor acima de 0 ou deixe vazio para poupança simples.",
		costsAdded:  "O que gastou inclui custos anuais da lista que não estavam nos gastos registados.",
		rowsNote:    "Só contam os objetivos da tabela. Uma linha que acrescente não tem fórmulas.",
		otherAnswer: "Com os valores que o Norviq pôs neste ficheiro, a resposta dele a \"A tempo?\" é outra para:",
		more:        "e mais %d",
		fixedNote: "Valor fixo: o que um objetivo investido ou uma poupança com juros leva todos os meses, ou o que paga numa dívida além da prestação mínima. " +
			"Deixe vazio para poupança simples. Um novo preço ou uma nova data não o altera. Esta folha conta meses inteiros e não conta juros, por isso o Norviq pode dar valores um pouco diferentes.",
		disclaimer:   "Informação geral, não é aconselhamento financeiro.",
		monthsUsed:   "Os seus gastos vêm de %d dos últimos 12 meses: os que o Norviq pôde usar.",
		otherPillars: "Os Fundamentais incluem também os grupos de orçamento que criou.", //nolint:misspell // Portuguese
		converted:    "Os valores noutras moedas foram convertidos à taxa de câmbio mais recente.",
		goalsLeftOut: "Fora deste ficheiro, por faltar um preço de mercado ou uma taxa de câmbio ou por um valor ser demasiado grande:",
		costsLeftOut: "Custos anuais fora da lista, por faltar uma taxa de câmbio: %d.",
		sideBySide:   "No Norviq, os seus objetivos partilham o dinheiro ao mesmo tempo. Esta folha paga primeiro a data mais próxima, por isso os valores podem ser diferentes.",
		parked:       "Os objetivos em espera não estão neste ficheiro.",
		mailSubject:  "Os seus objetivos numa folha de cálculo",
		mailBody: "Olá,\n\nAqui está a folha de cálculo com os seus objetivos que pediu no Norviq. Mude as células creme para ver o efeito de " +
			"outro preço, outra data ou outro valor. O que mudar fica no ficheiro: não altera o seu plano no Norviq.\n\n" +
			"Não fez este pedido? Então outra pessoa pode ter entrado na sua conta. Mude a palavra-passe nas definições.\n\n" +
			"Informação geral, não é aconselhamento financeiro.\n\nNorviq\n",
		signAfter: true,
	},
}

// moneyFormat is a number format for whole amounts of currency. It leaves the minus to the
// program: with a part of its own for it, Numbers shows two.
func moneyFormat(currency string, signAfter bool) string {
	sign, known := map[string]string{"EUR": "€", "USD": "$", "GBP": "£", "JPY": "¥", "BRL": "R$", "INR": "₹"}[currency]
	format := "#,##0"
	switch {
	case currency == "":
	case signAfter && known:
		format += `\ "` + sign + `"`
	case signAfter:
		format += `\ "` + currency + `"`
	case known:
		format = `"` + sign + `"` + format
	default:
		format = `"` + currency + ` "` + format
	}
	return format
}

// Where things are. Rows below the yearly costs move with their number.
const (
	rowAnswer    = 5
	rowIncome    = 8
	rowSpending  = 9
	rowMonths    = 10
	rowLeft      = 11
	rowGuess     = 12
	rowReal      = 13
	rowToGuess   = 14
	rowExtra     = 15
	rowTakeHome  = 8
	rowFixedCost = 9
	rowFun       = 10
	rowSeemsLeft = 11
	rowGap       = 12
	rowListed    = 13
	rowUnknown   = 14
	rowLists     = 18 // the first row of the start, and the headings of the yearly costs
	firstCost    = rowLists + 1

	fewestCosts = 5
	fewestGoals = 8
	// mostGoalsOnePage is from where on a single page is too small to read.
	mostGoalsOnePage = 20
	// noteCharacters is about what fits on one line across the page.
	noteCharacters = 115
	highestRow     = 409 // points, the most a spreadsheet takes
	// Names in a note.
	mostNames      = 5
	nameCharacters = 60
)

// result is a calculated value as the cell stores it: nothing when it is not
// known.
func result(v *float64) any {
	if v == nil {
		return ""
	}
	return *v
}

// entry is an input in cents, or an empty cell.
func entry(v *float64) any {
	if v == nil {
		return nil
	}
	return math.Round(*v*100) / 100
}

func cents(v float64) float64 { return math.Round(v*100) / 100 }

// workbookFigures is what the formulas above the goals come to.
type workbookFigures struct {
	left, real, toGuess, have     *float64
	seemsLeft, gap, unknown       *float64
	listed                        float64
	need, difference, coveredPart *float64
}

func (in *workbookInput) figures(rows []goalFigures) workbookFigures {
	var f workbookFigures
	value := func(v float64) *float64 { return &v }
	if in.income != nil && in.spending != nil {
		f.left = value(cents(*in.income) - cents(*in.spending))
		f.real = value(*f.left / math.Max(1, float64(in.months)))
		f.have = value(*f.real)
		if in.extra != nil {
			f.have = value(*f.real + cents(*in.extra))
		}
		if in.guess != nil {
			f.toGuess = value(*f.real - cents(*in.guess))
		}
	}
	for _, cost := range in.costs {
		f.listed += cents(cost.amount)
	}
	f.listed /= 12
	if in.takeHome != nil {
		f.seemsLeft = value(cents(*in.takeHome) - cents(*in.fundamentals) - cents(*in.fun))
		if f.real != nil {
			f.gap = value(math.Max(0, *f.seemsLeft-*f.real))
			f.unknown = value(math.Max(0, *f.gap-f.listed))
		}
	}
	if len(rows) > 0 {
		f.need = value(0)
		for _, r := range rows {
			*f.need = math.Max(*f.need, r.need)
		}
	}
	if f.have != nil && f.need != nil {
		f.difference = value(*f.have - *f.need)
		if *f.need > 0 {
			part := math.Trunc((*f.have / *f.need + coverNoise)*100) / 100
			f.coveredPart = value(math.Max(0, math.Min(1, part)))
		}
	}
	return f
}

// coverNoise lifts a share that is a whole percent but for its float error.
const coverNoise = 1e-9

// goalFigures is what the formulas of one goal come to. months is how long is
// left, total is all that it takes by its date, and need is the level amount
// that pays everything due by then. onTime is the money that is enough for it.
// order ranks the goals: by date, then by row.
type goalFigures struct {
	months, total, fixed, need, onTime, order float64
	passed                                    bool // its date is before the first month
	goalSums
}

// goalSums adds up the goals up to one of them in their order, and what the
// later ones take every month.
type goalSums struct {
	due, fixed, laterFixed float64
}

// orderStep is more than there are rows.
const orderStep = 1000

func sumGoals(rows []goalFigures, order float64) goalSums {
	var sums goalSums
	for _, r := range rows {
		if r.order <= order {
			sums.due += r.total
			sums.fixed += r.fixed
		} else {
			sums.laterFixed += r.fixed
		}
	}
	return sums
}

func (in *workbookInput) goalFigures() []goalFigures {
	rows := make([]goalFigures, len(in.goals))
	for i, g := range in.goals {
		r := &rows[i]
		r.passed = g.month < in.first
		r.months = float64(max(1, int(g.month-in.first)+1))
		r.order = r.months*orderStep + float64(i+1)
		if g.fixed != nil {
			r.fixed = cents(*g.fixed)
			r.total = r.fixed * r.months
		} else {
			r.total = math.Max(0, cents(g.price)-cents(g.saved))
		}
	}
	for i := range rows {
		r := &rows[i]
		r.goalSums = sumGoals(rows, r.order)
		if r.total != 0 {
			r.need = (r.due + r.months*r.laterFixed) / r.months
		}
		r.onTime = r.need
		if in.goals[i].fixed != nil {
			r.onTime = r.goalSums.fixed // fixed amounts are paid before the rest
		}
	}
	return rows
}

// enoughNoise is how far below an amount money still counts as enough, in the
// sheet's formulas too.
const enoughNoise = 0.005

func (t *workbookText) status(g *workbookGoal, r goalFigures, have *float64) string {
	switch {
	case r.total == 0 && g.fixed == nil:
		return t.done
	case r.passed:
		return t.late
	case r.total == 0:
		return t.onTime
	case have == nil:
		return ""
	case *have+enoughNoise >= r.onTime:
		return t.onTime
	}
	return t.late
}

// file lays the sheet out.
func (in *workbookInput) file(t *workbookText) ([]byte, error) {
	money := moneyFormat(in.currency, t.signAfter)
	var (
		label       = cellStyle{lines: linesBottom}
		labelBold   = cellStyle{lines: linesBottom, bold: true}
		amount      = cellStyle{lines: linesBottom, format: money, align: "right"}
		amountBold  = cellStyle{lines: linesBottom, format: money, align: "right", bold: true}
		inputAmount = cellStyle{fill: colorCream, lines: linesAll, format: money, align: "right"}
		inputNumber = cellStyle{fill: colorCream, lines: linesAll, format: "0", align: "center"}
		inputText   = cellStyle{fill: colorCream, lines: linesAll}
		head        = cellStyle{size: 12, bold: true, color: colorGold}
		small       = cellStyle{size: 9, color: colorMuted}
		columnHead  = cellStyle{size: 9, color: colorMuted, bold: true, lines: linesBottom, wrap: true}
		tileLabel   = cellStyle{size: 9, color: colorMuted, fill: colorTile}
		working     = cellStyle{size: 9, color: colorMuted, format: "0.00"}
	)
	var (
		costRows  = max(fewestCosts, len(in.costs)+1)
		goalRows  = max(fewestGoals, len(in.goals)+2)
		lastCost  = firstCost + costRows - 1
		goalsHead = lastCost + 2
		firstGoal = goalsHead + 3
		lastGoal  = firstGoal + goalRows - 1
	)
	rows := in.goalFigures()
	f := in.figures(rows)
	b := newSheetBuilder()
	goalColumn := func(column string) string {
		return fmt.Sprintf("$%s$%d:$%s$%d", column, firstGoal, column, lastGoal)
	}

	b.set('B', 1, sheetCell{value: t.title, style: cellStyle{size: 18, bold: true, color: colorNavy}})
	b.set('B', 2, sheetCell{value: t.subtitle, style: cellStyle{color: colorMuted}})
	b.heights[1], b.heights[rowAnswer], b.heights[rowAnswer+1] = 30, 30, 10

	// The answer.
	for _, tile := range []struct {
		first, last    byte
		label, formula string
		value          *float64
		format         string
	}{
		{'B', 'C', t.need, fmt.Sprintf(`IF(MAX(%s)=0,"",MAX(%s))`, goalColumn("K"), goalColumn("Q")), f.need, money},
		{'D', 'E', t.have, `IF(D13="","",D13+D15)`, f.have, money},
		{'F', 'G', t.difference, `IF(OR(D5="",B5=""),"",D5-B5)`, f.difference, money},
		{'H', 'I', t.covered, `IF(OR(D5="",B5=""),"",IF(B5=0,"",MAX(0,MIN(1,ROUNDDOWN(D5/B5+0.000000001,2)))))`, f.coveredPart, "0%"},
	} {
		b.span(tile.first, tile.last, rowAnswer-1, sheetCell{value: tile.label, style: tileLabel})
		b.span(tile.first, tile.last, rowAnswer, sheetCell{
			value: result(tile.value), formula: tile.formula,
			style: cellStyle{size: 18, bold: true, fill: colorTile, format: tile.format, align: "left"},
		})
	}

	// What is really left, and a typical month.
	headRow := func(row int, left, right string) {
		b.set('B', row, sheetCell{value: left, style: head})
		b.set('F', row, sheetCell{value: right, style: head})
		b.heights[row] = 22
	}
	left := func(row int, text string, style cellStyle, c sheetCell) {
		b.set('B', row, sheetCell{value: text, style: style})
		b.set('C', row, sheetCell{style: label})
		b.set('D', row, c)
	}
	right := func(row int, text string, style cellStyle, c sheetCell) {
		b.span('F', 'H', row, sheetCell{value: text, style: style})
		b.set('I', row, c)
	}
	headRow(rowIncome-1, t.realHead, t.typicalHead)
	left(rowIncome, t.income, label, sheetCell{value: entry(in.income), style: inputAmount})
	left(rowSpending, t.spending, label, sheetCell{value: entry(in.spending), style: inputAmount})
	left(rowMonths, t.months, label, sheetCell{value: float64(in.months), style: inputNumber})
	left(rowLeft, t.left, label, sheetCell{value: result(f.left), formula: `IF(OR(ISBLANK(D8),ISBLANK(D9)),"",D8-D9)`, style: amount})
	left(rowGuess, t.guess, label, sheetCell{value: entry(in.guess), style: inputAmount})
	left(rowReal, t.real, labelBold, sheetCell{value: result(f.real), formula: `IF(OR(D11="",ISBLANK(D10)),"",D11/MAX(1,D10))`, style: amountBold})
	left(rowToGuess, t.toGuess, label, sheetCell{value: result(f.toGuess), formula: `IF(OR(ISBLANK(D12),D13=""),"",D13-D12)`, style: amount})
	left(rowExtra, t.extra, label, sheetCell{value: entry(in.extra), style: inputAmount})

	right(rowTakeHome, t.takeHome, label, sheetCell{value: entry(in.takeHome), style: inputAmount})
	right(rowFixedCost, t.fundamentals, label, sheetCell{value: entry(in.fundamentals), style: inputAmount})
	right(rowFun, t.fun, label, sheetCell{value: entry(in.fun), style: inputAmount})
	right(rowSeemsLeft, t.seemsLeft, label, sheetCell{value: result(f.seemsLeft), formula: `IF(ISBLANK(I8),"",I8-I9-I10)`, style: amount})
	right(rowGap, t.gap, labelBold, sheetCell{value: result(f.gap), formula: `IF(OR(I11="",D13=""),"",MAX(0,I11-D13))`, style: amountBold})
	right(rowListed, t.listed, label, sheetCell{value: f.listed, formula: fmt.Sprintf("SUM(I%d:I%d)/12", firstCost, lastCost), style: amount})
	right(rowUnknown, t.unknown, label, sheetCell{value: result(f.unknown), formula: `IF(I12="","",MAX(0,I12-I13))`, style: amount})
	b.heights[rowExtra+1] = 10

	// When it starts, and the yearly costs.
	headRow(rowLists-1, t.startHead, t.costsHead)
	start := in.first.start()
	left(rowLists, t.firstMonth, label, sheetCell{value: float64(start.Month()), style: inputNumber})
	left(rowLists+1, t.year, label, sheetCell{value: float64(start.Year()), style: inputNumber})
	b.span('B', 'D', rowLists+3, sheetCell{value: t.hint, style: small})
	heading := func(align string) cellStyle {
		style := columnHead
		style.align = align
		return style
	}
	b.span('F', 'G', rowLists, sheetCell{value: t.cost, style: heading("")})
	b.set('H', rowLists, sheetCell{value: t.month, style: heading("center")})
	b.set('I', rowLists, sheetCell{value: t.yearly, style: heading("right")})
	for i := range costRows {
		name, month, cost := sheetCell{style: inputText}, sheetCell{style: inputNumber}, sheetCell{style: inputAmount}
		if i < len(in.costs) {
			name.value, month.value, cost.value = in.costs[i].name, float64(in.costs[i].month), entry(&in.costs[i].amount)
		}
		b.span('F', 'G', firstCost+i, name)
		b.set('H', firstCost+i, month)
		b.set('I', firstCost+i, cost)
	}
	b.heights[lastCost+1] = 10

	// The goals.
	b.set('B', goalsHead, sheetCell{value: t.goalsHead, style: head})
	b.heights[goalsHead] = 22
	b.set('B', goalsHead+1, sheetCell{value: t.goalsNote, style: small})
	b.heights[goalsHead+2] = 28
	for i, text := range []string{t.goal, t.price, t.saved, t.month, t.goalYear, t.fixed, t.monthly, t.onTimeHead} {
		align := []string{"", "right", "right", "center", "center", "right", "right", "right"}[i]
		b.set('B'+byte(i), goalsHead+2, sheetCell{value: text, style: heading(align)})
	}
	for i := range goalRows {
		row := firstGoal + i
		b.heights[row] = 19
		inputs := [6]any{}
		results := [2]any{"", ""} // status and monthly amount
		r := goalFigures{goalSums: sumGoals(rows, 0)}
		if i < len(in.goals) {
			g := &in.goals[i]
			r = rows[i]
			at := g.month.start()
			inputs = [6]any{g.name, cents(g.price), cents(g.saved), float64(at.Month()), float64(at.Year()), entry(g.fixed)}
			monthly := r.total / r.months
			if g.fixed != nil {
				monthly = r.fixed
			}
			results[0], results[1] = t.status(g, r, f.have), monthly
		}
		for j, style := range []cellStyle{inputText, inputAmount, inputAmount, inputNumber, inputNumber, inputAmount} {
			b.set('B'+byte(j), row, sheetCell{value: inputs[j], style: style})
		}
		formula := func(pattern string) string {
			return strings.NewReplacer("#", fmt.Sprint(row), "{L}", goalColumn("L"), "{M}", goalColumn("M"), "{S}", goalColumn("S")).Replace(pattern)
		}
		b.set('H', row, sheetCell{value: results[1], formula: formula(`IF(K#=0,"",IF(ISBLANK(G#),L#/K#,G#))`), style: amount})
		b.set('I', row, sheetCell{
			value: results[0], style: cellStyle{lines: linesBottom, bold: true, align: "right"},
			formula: formula(`IF(K#=0,"",IF(IF(ISBLANK(G#),L#,1)=0,"` + t.done + `",IF(T#<1,"` + t.late + `",IF(L#=0,"` + t.onTime + `",IF($D$5="","",IF($D$5+0.005>=R#,"` + t.onTime + `","` + t.late + `"))))))`),
		})
		// The months to its date, below 1 when that has passed.
		var toDate any = ""
		if i < len(in.goals) {
			toDate = float64(in.goals[i].month-in.first) + 1
		}
		b.set('T', row, sheetCell{
			value: toDate, style: working,
			formula: formula(fmt.Sprintf(`IF(OR(ISBLANK(C#),ISBLANK(F#),ISBLANK($D$%[1]d),ISBLANK($D$%[2]d)),"",(F#-$D$%[2]d)*12+IF(ISBLANK(E#),12,E#)-$D$%[1]d+1)`, rowLists, rowLists+1)),
		})
		for column, w := range map[byte]struct {
			value   float64
			formula string
		}{
			'K': {r.months, `IF(T#="",0,MAX(1,T#))`},
			'L': {r.total, `IF(K#=0,0,IF(ISBLANK(G#),MAX(0,C#-D#),G#*K#))`},
			'M': {r.fixed, `IF(OR(K#=0,ISBLANK(G#)),0,G#)`},
			'N': {r.due, `SUMIF({S},"<="&S#,{L})`},
			'O': {r.laterFixed, `SUMIF({S},">"&S#,{M})`},
			'P': {r.goalSums.fixed, `SUMIF({S},"<="&S#,{M})`},
			'Q': {r.need, `IF(L#=0,0,(N#+K#*O#)/K#)`},
			'R': {r.onTime, `IF(OR(K#=0,ISBLANK(G#)),Q#,P#)`},
			'S': {r.order, fmt.Sprintf(`IF(K#=0,0,K#*%d+%d)`, orderStep, i+1)},
		} {
			b.set(column, row, sheetCell{value: w.value, formula: formula(w.formula), style: working})
		}
	}
	b.heights[lastGoal+1] = 10

	// Notes.
	row := lastGoal + 2
	for _, text := range append(append([]string{}, in.notes...), t.fixedNote, t.rowsNote, t.disclaimer) {
		b.span('B', 'I', row, sheetCell{value: text, style: cellStyle{size: 9, color: colorMuted, wrap: true, top: true}})
		b.heights[row] = math.Min(highestRow, float64(2+12*(1+len([]rune(text))/noteCharacters)))
		row++
	}
	b.set('B', row, sheetCell{value: "norviq.org", style: cellStyle{size: 9, bold: true, color: colorGold}})

	statuses := fmt.Sprintf("I%d:I%d", firstGoal, lastGoal)
	goals := func(first, last string) string { return fmt.Sprintf("%s%d:%s%d", first, firstGoal, last, lastGoal) }
	file := workbookFile{
		name: t.sheet, cells: b, printArea: fmt.Sprintf("$A$1:$J$%d", row), onePage: goalRows <= mostGoalsOnePage,
		columns: []sheetColumn{
			{'A', 'A', 2, false},
			{'B', 'B', 29, false},
			{'C', 'C', 12, false},
			{'D', 'D', 13, false},
			{'E', 'E', 8, false},
			{'F', 'F', 9, false},
			{'G', 'H', 14, false},
			{'I', 'I', 13, false},
			{'J', 'J', 2, false},
			{'K', 'T', 9, true},
		},
		colors: []colorRule{
			{"F5", "lessThan", "-0.005", dxfLate},
			{"F5", "greaterThanOrEqual", "-0.005", dxfGood},
			{statuses, "equal", `"` + t.late + `"`, dxfLate},
			{statuses, "equal", `"` + t.onTime + `"`, dxfGood},
			{statuses, "equal", `"` + t.done + `"`, dxfGood},
		},
		inputs: []inputRule{
			{
				area: fmt.Sprintf("%s H%d:H%d D%d D%d", goals("E", "E"), firstCost, lastCost, rowLists, rowMonths),
				list: "1,2,3,4,5,6,7,8,9,10,11,12", message: t.monthError,
			},
			{area: fmt.Sprintf("%s D%d", goals("F", "F"), rowLists+1), low: 2020, high: 2200, message: t.yearError},
			{
				area:    fmt.Sprintf("%s D8:D9 D12 D15 I8:I10 I%d:I%d", goals("C", "D"), firstCost, lastCost),
				message: t.amountError,
			},
			// A 0 would say that the goal costs nothing.
			{area: goals("G", "G"), above: true, message: t.fixedError},
		},
	}
	return file.bytes()
}
