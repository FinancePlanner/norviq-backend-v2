package marketmood

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"norviq-api/internal/features/marketbrief"
	"norviq-api/internal/store/marketmooddb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SourceNorviq marks the scores computed here. Readings of different sources
// are never compared with each other.
const SourceNorviq = "norviq"

func sessionDay(date string) (time.Time, error) { return time.Parse(time.DateOnly, date) }

// loadReadings returns the stored readings from a day on, oldest first.
func loadReadings(ctx context.Context, q *marketmooddb.Queries, from time.Time) ([]Reading, error) {
	rows, err := q.MoodReadings(ctx, marketmooddb.MoodReadingsParams{Source: SourceNorviq, FromDate: from})
	if err != nil {
		return nil, err
	}
	out := make([]Reading, len(rows))
	for i := range rows {
		r := Reading{Date: rows[i].SessionDate.Format(time.DateOnly), Score: int(rows[i].Score), Band: Band(rows[i].Band)}
		if err := json.Unmarshal(rows[i].Components, &r.Components); err != nil {
			return nil, err
		}
		out[i] = r
	}
	return out, nil
}

// storeReadings writes rs in one transaction. A session already stored under
// the current rule version keeps the reading it was published with.
func storeReadings(ctx context.Context, db *pgxpool.Pool, rs []Reading) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		q := marketmooddb.New(tx)
		for _, r := range rs {
			day, err := sessionDay(r.Date)
			if err != nil {
				return err
			}
			components, err := json.Marshal(r.Components)
			if err != nil {
				return err
			}
			if err := q.UpsertMoodReading(ctx, marketmooddb.UpsertMoodReadingParams{
				Source: SourceNorviq, SessionDate: day, Score: int32(r.Score), Band: string(r.Band), //nolint:gosec // 0 to 100
				Components: components, RuleVersion: RuleVersion,
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// preferences is a user's alert opt-in.
type preferences struct {
	Enabled  bool   `json:"enabled"`
	Language string `json:"language"`
}

// getPreferences returns the opt-in; no row means off, in English.
func getPreferences(ctx context.Context, q *marketmooddb.Queries, user uuid.UUID) (preferences, error) {
	row, err := q.GetMoodPreference(ctx, user)
	if errors.Is(err, pgx.ErrNoRows) {
		return preferences{Language: marketbrief.LanguageEn}, nil
	}
	if err != nil {
		return preferences{}, err
	}
	return preferences{Enabled: row.Enabled, Language: row.Language}, nil
}
