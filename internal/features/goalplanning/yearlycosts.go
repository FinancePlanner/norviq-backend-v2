package goalplanning

import (
	"context"
	"strings"
	"unicode/utf8"

	"norviq-api/internal/apijson"
	"norviq-api/internal/auth"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/platform/swiftjson"
	"norviq-api/internal/store/goalplanningdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v5"
)

// Yearly costs: what the user pays once a year, always in the same month.

const (
	maximumYearlyCosts    = 100
	maximumYearlyCostName = 80 // characters
)

func yearlyCostNotFound() *httpx.Error { return httpx.NotFound("Yearly cost not found") }

// validate checks a cost, and tidies its name and currency.
func (in *yearlyCostInput) validate() error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > maximumYearlyCostName {
		return httpx.Unprocessable("A yearly cost needs a name of at most 80 characters")
	}
	if strings.ContainsRune(in.Name, 0) {
		// The database cannot store it.
		return httpx.Unprocessable("The name of a yearly cost has a character that is not allowed")
	}
	if !(in.Amount > 0) || in.Amount > maximumAmount {
		return httpx.Unprocessable("The amount of a yearly cost is out of range")
	}
	iso, unit, ok := fx.Normalize(in.Currency)
	if !ok || unit != 1 || !fx.Supported(iso) {
		return httpx.Unprocessable("This currency is not supported")
	}
	in.Currency = iso
	if in.Month < 1 || in.Month > 12 {
		return httpx.Unprocessable("The month of a yearly cost must be between 1 and 12")
	}
	return nil
}

func yearlyCostDTO(id uuid.UUID, name string, amount float64, currency string, month int) YearlyCost {
	return YearlyCost{ID: apijson.FormatUUID(id), Name: name, Amount: amount, Currency: currency, Month: month}
}

// yearlyCosts are the user's costs by month.
func (s *service) yearlyCosts(ctx context.Context, userID uuid.UUID) ([]YearlyCost, error) {
	rows, err := s.q.ListYearlyCosts(ctx, userID)
	if err != nil {
		return nil, err
	}
	costs := make([]YearlyCost, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		costs = append(costs, yearlyCostDTO(r.ID, r.Name, r.Amount, r.Currency, int(r.Month)))
	}
	return costs, nil
}

// convertCosts is costs in the plan's currency, without those that have no rate
// or are too large to calculate with. The API stores none that large.
func convertCosts(ctx context.Context, c *converter, costs []YearlyCost) ([]yearlyCost, error) {
	yearly := make([]yearlyCost, 0, len(costs))
	for _, cost := range costs {
		if !calculable(cost.Amount) {
			continue
		}
		amount, ok, err := c.into(ctx, cost.Amount, cost.Currency)
		if err != nil {
			return nil, err
		}
		if ok {
			yearly = append(yearly, yearlyCost{name: cost.Name, amount: amount, month: cost.Month})
		}
	}
	return yearly, nil
}

// addYearlyCost stores a validated cost. Those of one user are added one after
// the other, so that they cannot go over the limit together.
func (s *service) addYearlyCost(ctx context.Context, userID uuid.UUID, in *yearlyCostInput) (uuid.UUID, error) {
	id, now := uuid.New(), s.now()
	return id, pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := q.LockYearlyCosts(ctx, userID); err != nil {
			return err
		}
		count, err := q.CountYearlyCosts(ctx, userID)
		if err != nil {
			return err
		}
		if count >= maximumYearlyCosts {
			return httpx.Unprocessable("You can have at most 100 yearly costs")
		}
		return q.InsertYearlyCost(ctx, goalplanningdb.InsertYearlyCostParams{
			ID: id, UserID: userID, Name: in.Name, Amount: in.Amount, Currency: in.Currency,
			Month:     int16(in.Month), //nolint:gosec // validate accepts 1 to 12 only
			CreatedAt: now, UpdatedAt: now,
		})
	})
}

func (h *handler) listYearlyCosts(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	costs, err := h.svc.yearlyCosts(c.Request().Context(), s.UserID)
	if err != nil {
		return err
	}
	return httpx.OK(c, costs)
}

func (h *handler) createYearlyCost(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	var in yearlyCostInput
	if err := swiftjson.DecodeRequest(c, &in); err != nil {
		return err
	}
	if err := in.validate(); err != nil {
		return err
	}
	id, err := h.svc.addYearlyCost(c.Request().Context(), s.UserID, &in)
	if err != nil {
		return err
	}
	return httpx.OK(c, yearlyCostDTO(id, in.Name, in.Amount, in.Currency, in.Month))
}

func (h *handler) updateYearlyCost(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	id, ok := portfolios.ParseSwiftUUID(c.Param("id"))
	if !ok {
		return yearlyCostNotFound()
	}
	var in yearlyCostInput
	if err := swiftjson.DecodeRequest(c, &in); err != nil {
		return err
	}
	if err := in.validate(); err != nil {
		return err
	}
	n, err := h.svc.q.UpdateOwnedYearlyCost(c.Request().Context(), goalplanningdb.UpdateOwnedYearlyCostParams{
		ID: id, UserID: s.UserID, Name: in.Name, Amount: in.Amount, Currency: in.Currency,
		Month:     int16(in.Month), //nolint:gosec // validate accepts 1 to 12 only
		UpdatedAt: h.svc.now(),
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return yearlyCostNotFound()
	}
	return httpx.OK(c, yearlyCostDTO(id, in.Name, in.Amount, in.Currency, in.Month))
}

func (h *handler) deleteYearlyCost(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	id, ok := portfolios.ParseSwiftUUID(c.Param("id"))
	if !ok {
		return yearlyCostNotFound()
	}
	n, err := h.svc.q.DeleteOwnedYearlyCost(c.Request().Context(), goalplanningdb.DeleteOwnedYearlyCostParams{ID: id, UserID: s.UserID})
	if err != nil {
		return err
	}
	if n == 0 {
		return yearlyCostNotFound()
	}
	return httpx.NoContent(c)
}
