package goalplanning_test

import (
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"norviq-api/internal/features/goalplanning"

	"github.com/google/uuid"
)

const costsPath = "/v1/yearly-costs"

func costBody(name string, amount float64, currency string, month int) map[string]any {
	return map[string]any{"name": name, "amount": amount, "currency": currency, "month": month}
}

func (a *planAPI) cost(body map[string]any) goalplanning.YearlyCost {
	a.t.Helper()
	r := a.Do(http.MethodPost, costsPath, a.token, body)
	expectStatus(a.t, r, http.StatusOK, "")
	var c goalplanning.YearlyCost
	r.JSON(a.t, &c)
	return c
}

func (a *planAPI) costs(token string) []goalplanning.YearlyCost {
	a.t.Helper()
	r := a.Do(http.MethodGet, costsPath, token, nil)
	expectStatus(a.t, r, http.StatusOK, "")
	if string(r.Body) == "null" {
		a.t.Error("the list is null")
	}
	var costs []goalplanning.YearlyCost
	r.JSON(a.t, &costs)
	return costs
}

func TestYearlyCosts(t *testing.T) {
	a := newPlanAPI(t, "")
	if costs := a.costs(a.token); len(costs) != 0 {
		t.Fatalf("costs %+v", costs)
	}
	holiday := a.cost(costBody("Holiday", 900, "EUR", 8))
	insurance := a.cost(costBody("  Car insurance ", 600, "usd", 3))
	want := goalplanning.YearlyCost{ID: insurance.ID, Name: "Car insurance", Amount: 600, Currency: "USD", Month: 3}
	if insurance != want || insurance.ID != strings.ToUpper(insurance.ID) || insurance.ID == "" {
		t.Errorf("created %+v, want %+v", insurance, want)
	}
	if costs := a.costs(a.token); len(costs) != 2 || costs[0] != insurance || costs[1] != holiday {
		t.Errorf("costs %+v, want them by month", costs)
	}

	r := a.Do(http.MethodPut, costsPath+"/"+strings.ToLower(insurance.ID), a.token, costBody("Insurance", 650, "EUR", 9))
	expectStatus(t, r, http.StatusOK, "")
	var edited goalplanning.YearlyCost
	r.JSON(t, &edited)
	want = goalplanning.YearlyCost{ID: insurance.ID, Name: "Insurance", Amount: 650, Currency: "EUR", Month: 9}
	if costs := a.costs(a.token); edited != want || len(costs) != 2 || costs[1] != want {
		t.Errorf("edited %+v, listed %+v, want %+v", edited, costs, want)
	}

	// Another user sees and changes nothing.
	_, other := a.env.user("other")
	if costs := a.costs(other); len(costs) != 0 {
		t.Errorf("another user sees %+v", costs)
	}
	for _, id := range []string{insurance.ID, uuid.NewString(), "insurance"} {
		expectStatus(t, a.Do(http.MethodPut, costsPath+"/"+id, other, costBody("Mine", 1, "EUR", 1)), http.StatusNotFound, "")
		expectStatus(t, a.Do(http.MethodDelete, costsPath+"/"+id, other, nil), http.StatusNotFound, "")
	}
	if costs := a.costs(a.token); len(costs) != 2 || costs[1] != want {
		t.Errorf("after another user's requests %+v", costs)
	}

	expectStatus(t, a.Do(http.MethodDelete, costsPath+"/"+insurance.ID, a.token, nil), http.StatusNoContent, "")
	expectStatus(t, a.Do(http.MethodDelete, costsPath+"/"+insurance.ID, a.token, nil), http.StatusNotFound, "")
	if costs := a.costs(a.token); len(costs) != 1 || costs[0] != holiday {
		t.Errorf("after deleting %+v", costs)
	}
}

func TestYearlyCostLimits(t *testing.T) {
	a := newPlanAPI(t, "")
	id := a.cost(costBody("First", 1, "EUR", 1)).ID
	eighty := strings.Repeat("é", 80)
	for name, tc := range map[string]struct {
		body   map[string]any
		status int
	}{
		"80 characters":       {costBody(eighty, 1, "EUR", 1), 200},
		"81 characters":       {costBody(eighty+"é", 1, "EUR", 1), 422},
		"a NUL in the name":   {costBody("Hol\x00iday", 1, "EUR", 1), 422},
		"no name":             {costBody("  ", 1, "EUR", 1), 422},
		"an amount of 0":      {costBody("Cost", 0, "EUR", 1), 422},
		"a negative amount":   {costBody("Cost", -1, "EUR", 1), 422},
		"the highest amount":  {costBody("Cost", 1e12, "EUR", 1), 200},
		"too much":            {costBody("Cost", 1.1e12, "EUR", 1), 422},
		"unsupported":         {costBody("Cost", 1, "TWD", 1), 422},
		"not a currency":      {costBody("Cost", 1, "euros", 1), 422},
		"pence":               {costBody("Cost", 1, "GBp", 1), 422},
		"December":            {costBody("Cost", 1, "EUR", 12), 200},
		"month 0":             {costBody("Cost", 1, "EUR", 0), 422},
		"month 13":            {costBody("Cost", 1, "EUR", 13), 422},
		"month out of range":  {costBody("Cost", 1, "EUR", 65537), 422},
		"without the amount":  {map[string]any{"name": "Cost", "currency": "EUR", "month": 1}, 400},
		"a month as a number": {map[string]any{"name": "Cost", "amount": 1, "currency": "EUR", "month": "March"}, 400},
	} {
		for method, path := range map[string]string{http.MethodPost: costsPath, http.MethodPut: costsPath + "/" + id} {
			if r := a.Do(method, path, a.token, tc.body); r.Status != tc.status {
				t.Errorf("%s, %s: %d %s, want %d", method, name, r.Status, r.Body, tc.status)
			}
		}
	}

	for range 100 - len(a.costs(a.token)) {
		a.cost(costBody("Cost", 1, "EUR", 1))
	}
	expectStatus(t, a.Do(http.MethodPost, costsPath, a.token, costBody("One more", 1, "EUR", 1)), http.StatusUnprocessableEntity, "100")
	expectStatus(t, a.Do(http.MethodPut, costsPath+"/"+id, a.token, costBody("Edited", 1, "EUR", 1)), http.StatusOK, "")
	_, other := a.env.user("other")
	expectStatus(t, a.Do(http.MethodPost, costsPath, other, costBody("Theirs", 1, "EUR", 1)), http.StatusOK, "")
}

// Requests at the same moment cannot go over the limit together. There are more
// of them than connections: those that wait must not keep the one that is being
// stored from its next query.
func TestYearlyCostLimitAtTheSameTime(t *testing.T) {
	a := newPlanAPI(t, "")
	a.exec(`INSERT INTO yearly_costs (id, user_id, name, amount, currency, month)
		SELECT gen_random_uuid(), $1, 'Cost', 1, 'EUR', 1 FROM generate_series(1, 99)`, a.user)
	var stored atomic.Int32
	var wg sync.WaitGroup
	for range 2 * a.Deps.DB.Config().MaxConns {
		wg.Go(func() {
			switch r := a.Do(http.MethodPost, costsPath, a.token, costBody("One more", 1, "EUR", 1)); r.Status {
			case http.StatusOK:
				stored.Add(1)
			case http.StatusUnprocessableEntity:
			default:
				t.Errorf("%d %s", r.Status, r.Body)
			}
		})
	}
	wg.Wait()
	if costs := len(a.costs(a.token)); costs != 100 || stored.Load() != 1 {
		t.Errorf("%d costs, %d of them stored now; want 100 and 1", costs, stored.Load())
	}
}

func TestYearlyCostsInThePlan(t *testing.T) {
	a := newPlanAPI(t, "")
	december := a.budget("2026-11", 3000)
	a.exec(`INSERT INTO budget_plan_items (id, snapshot_id, user_id, title, planned_amount, pillar, split_mode, user_share_percent)
		VALUES ($1, $2, $3, 'Rent', 2000, 'fundamentals', 'personal', 100)`, uuid.New(), december, a.user)
	a.spent("2026-11-10", "fundamentals", 2400)
	spentOn := a.cost(costBody("In November", 1200, "EUR", 11))
	missing := a.cost(costBody("Holiday", 600, "EUR", 8))
	noRate := a.cost(costBody("Visa", 240, "USD", 5))

	p := a.plan()
	wantNumber(t, "not in the spending", p.RealNumber.YearlyCostsNotInSpending, 50)
	wantNumber(t, "real number", p.RealNumber.Amount, 3000-2400-50)
	wantList(t, "missing currencies", p.MissingCurrencies, "USD")
	if p.TypicalMonth == nil {
		t.Fatal("no typical month")
	}
	wantNumber(t, "yearly costs per month", &p.TypicalMonth.YearlyCosts, 150)
	wantNumber(t, "gap", &p.TypicalMonth.Gap, 450)
	wantNumber(t, "not found", &p.TypicalMonth.NotFound, 300)
	if len(p.YearlyCosts) != 3 || p.YearlyCosts[0] != noRate || p.YearlyCosts[1] != missing || p.YearlyCosts[2] != spentOn {
		t.Errorf("yearly costs %+v", p.YearlyCosts)
	}
}
