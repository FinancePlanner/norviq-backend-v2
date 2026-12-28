package marketmood

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"norviq-api/internal/features/marketbrief"
	"norviq-api/internal/platform/push"
	"norviq-api/internal/store/marketmooddb"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// maxAlertAge is how long after the close an alert is still news. A later one
// is recorded but not sent.
const maxAlertAge = 12 * time.Hour

// alertLookback covers the readings an alert needs: the newest two and the one
// a week before.
const alertLookback = 30

// alerter records the bands the market settles into and pushes them.
type alerter struct {
	db *pgxpool.Pool
	// push is nil when alerts are off: bands are still recorded, so turning
	// alerts on later does not send an old one.
	push   *push.Service
	logger *slog.Logger
}

// evaluate records and sends the alert the newest readings call for, if any.
// It is safe to repeat: an alert is recorded once and sent only by the call
// that recorded it.
func (a alerter) evaluate(ctx context.Context, now time.Time) error {
	q := marketmooddb.New(a.db)
	latest, err := q.LatestMoodAlert(ctx, SourceNorviq)
	if err != nil {
		return err
	}
	if len(latest) == 0 {
		return a.seed(ctx)
	}
	rs, err := loadReadings(ctx, q, now.AddDate(0, 0, -alertLookback))
	if err != nil {
		return err
	}
	band, ok := NextAlert(Band(latest[0].Band), rs)
	if !ok {
		return nil
	}
	newest := rs[len(rs)-1]
	day, err := sessionDay(newest.Date)
	if err != nil {
		return err
	}
	// Recorded before it is sent: a crash in between loses one alert, the
	// other order could send it twice.
	n, err := q.InsertMoodAlert(ctx, marketmooddb.InsertMoodAlertParams{Source: SourceNorviq, SessionDate: day, Band: string(band)})
	if err != nil || n == 0 {
		return err
	}
	a.logger.Info("market_mood alert", "date", newest.Date, "band", string(band), "score", newest.Score)
	if a.push == nil {
		return nil
	}
	if now.Sub(sessionClose(day)) > maxAlertAge {
		a.logger.Info("market_mood alert not pushed: late", "date", newest.Date)
		return nil
	}
	total, err := a.send(ctx, q, rs)
	if err != nil {
		return err
	}
	a.logger.Info("market_mood push", "date", newest.Date, "delivered", total.Delivered, "failed", total.Failed)
	return q.MarkMoodAlertPushed(ctx, marketmooddb.MarkMoodAlertPushedParams{Source: SourceNorviq, SessionDate: day})
}

// seed records the alerts the stored history would have given, unsent, so the
// first real one is judged against the band the market is already in.
func (a alerter) seed(ctx context.Context) error {
	return pgx.BeginFunc(ctx, a.db, func(tx pgx.Tx) error {
		q := marketmooddb.New(tx)
		rs, err := loadReadings(ctx, q, time.Time{})
		if err != nil {
			return err
		}
		var last Band
		for i := range rs {
			band, ok := NextAlert(last, rs[:i+1])
			if !ok {
				continue
			}
			last = band
			day, err := sessionDay(rs[i].Date)
			if err != nil {
				return err
			}
			if _, err := q.InsertMoodAlert(ctx, marketmooddb.InsertMoodAlertParams{Source: SourceNorviq, SessionDate: day, Band: string(band)}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (a alerter) send(ctx context.Context, q *marketmooddb.Queries, rs []Reading) (push.Summary, error) {
	var total push.Summary
	for _, language := range []string{marketbrief.LanguageEn, marketbrief.LanguagePtPT} {
		users, err := q.MoodSubscribers(ctx, language)
		if err != nil {
			return total, err
		}
		if len(users) == 0 {
			continue
		}
		devices, err := a.push.Devices.ActiveForUsers(ctx, users)
		if err != nil {
			return total, err
		}
		newest := rs[len(rs)-1]
		title, body := alertText(rs, language)
		s := a.push.Sender.Send(ctx, push.MarketMood(string(newest.Band), newest.Date, title, body), devices)
		total.Delivered += s.Delivered
		total.Failed += s.Failed
	}
	return total, nil
}

var bandNames = map[Band]struct{ en, pt string }{
	BandExtremeFear:  {"Extreme fear", "Medo extremo"},
	BandFear:         {"Fear", "Medo"},
	BandNeutral:      {"Neutral", "Neutro"},
	BandGreed:        {"Greed", "Ganância"},
	BandExtremeGreed: {"Extreme greed", "Ganância extrema"},
}

// alertText states what happened and leaves what to do about it to the reader.
func alertText(rs []Reading, language string) (title, body string) {
	newest := rs[len(rs)-1]
	name := bandNames[newest.Band]
	var weekAgo *Reading
	for _, c := range Comparisons(rs) {
		if c.Period == periodWeek {
			weekAgo = &c.Reading
		}
	}
	if language == marketbrief.LanguagePtPT {
		title = "Sentimento do mercado: " + name.pt
		body = fmt.Sprintf("Fechou em %d de 100, o segundo fecho seguido em %s.", newest.Score, name.pt)
		if weekAgo != nil {
			body += fmt.Sprintf(" Há uma semana estava em %d.", weekAgo.Score)
		}
		return title, body
	}
	title = "Market mood: " + name.en
	body = fmt.Sprintf("It closed at %d of 100, the second close in a row in %s.", newest.Score, name.en)
	if weekAgo != nil {
		body += fmt.Sprintf(" A week ago it was %d.", weekAgo.Score)
	}
	return title, body
}
