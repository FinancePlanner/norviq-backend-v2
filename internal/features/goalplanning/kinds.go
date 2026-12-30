package goalplanning

import (
	"context"
	"errors"

	"norviq-api/internal/store/goalplanningdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// freeActiveGoals is how many active goals the free plan includes. Paused
// ("parked") goals are unlimited.
const freeActiveGoals = 2

// goalKind decides which rules a goal follows. It is Go-only: installed
// iPhones fail to decode the whole list on an unknown goalType or status, so
// a new sort of goal is never a new value of those.
type goalKind string

const (
	kindInvest  goalKind = "invest"
	kindSavings goalKind = "savings"
	kindDebt    goalKind = "debt"
)

func (goalKind) SwiftEnum() (string, []string, bool) {
	return "FinancialGoalKind", []string{string(kindInvest), string(kindSavings), string(kindDebt)}, false
}

// reportedPortfolio is the portfolioListId a client is told. It is always a
// valid id: the iPhone goals screen requires the field and its Scenarios
// screen requires it to be a UUID, and either failure empties a whole list. A
// goal without a portfolio reports the user's default one, or the zero id.
func (s *service) reportedPortfolio(ctx context.Context, q *goalplanningdb.Queries, goal *goalplanningdb.FinancialGoal) (uuid.UUID, error) {
	if goal.PortfolioListID != nil {
		return *goal.PortfolioListID, nil
	}
	id, err := q.FallbackPortfolioID(ctx, goal.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil
	}
	return id, err
}
