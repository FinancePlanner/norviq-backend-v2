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

// maxAlertAge is how long after 16:00 in New York an alert is still news, on
// early closes too. A later one
// is recorded but not sent.
const maxAlertAge = 12 * time.Hour

// alertLookback is how many days of readings are loaded at least: an alert
// needs the newest two and the one a week before.
const alertLookback = 30

// alerter records the bands the market settles into and pushes them.
type alerter struct {
	db *pgxpool.Pool
	// push is nil when alerts are off: bands are still recorded, so turning
	// alerts on later does not send an old one.
	push   *push.Service
	logger *slog.Logger
}

// evaluate records the alerts called for since the last one and sends the one
// for the newest session, if any. It is safe to repeat: an alert is recorded
// once and sent only by the call that recorded it.
//
// Every reading since the last alert is judged, not just the newest: after an
// outage the sessions missed are stored together, and an alert among them
// changes what the next one is measured against. With no alert on record this
// is the first run: the whole history is judged and nothing is sent.
func (a alerter) evaluate(ctx context.Context, now time.Time) error {
	q := marketmooddb.New(a.db)
	latest, err := q.LatestMoodAlert(ctx, SourceNorviq)
	if err != nil {
		return err
	}
	var last Band
	var after string
	var from time.Time
	first := len(latest) == 0
	if !first {
		last, after = Band(latest[0].Band), latest[0].SessionDate.Format(time.DateOnly)
		from = latest[0].SessionDate
		if lookback := now.AddDate(0, 0, -alertLookback); lookback.Before(from) {
			from = lookback
		}
	}
	rs, err := loadReadings(ctx, q, from)
	if err != nil {
		return err
	}
	alerts := alertsAfter(last, after, rs)
	if len(alerts) == 0 {
		return nil
	}
	newest := rs[len(rs)-1]
	day, err := sessionDay(newest.Date)
	if err != nil {
		return err
	}
	var to []recipients
	if alerts[len(alerts)-1].Date == newest.Date && !first && a.push != nil {
		if now.Sub(sessionClose(day)) > maxAlertAge {
			a.logger.Info("market_mood alert not pushed: late", "date", newest.Date)
		} else if to, err = a.recipients(ctx, q); err != nil { // before recording, so a failure here is retried
			return err
		}
	}
	// Recorded before it is sent: a crash in between loses one alert, the
	// other order could send it twice.
	recorded, err := a.record(ctx, alerts)
	if err != nil || !recorded || len(to) == 0 {
		return err
	}
	var total push.Summary
	for _, r := range to {
		title, body := alertText(rs, r.language)
		sent := a.push.Sender.Send(ctx, push.MarketMood(string(newest.Band), newest.Date, title, body), r.devices)
		total.Delivered += sent.Delivered
		total.Failed += sent.Failed
	}
	a.logger.Info("market_mood push", "date", newest.Date, "delivered", total.Delivered, "failed", total.Failed)
	return q.MarkMoodAlertPushed(ctx, marketmooddb.MarkMoodAlertPushedParams{Source: SourceNorviq, SessionDate: day})
}

// alertsAfter returns the readings of rs (oldest first) later than the session
// after that call for an alert, judged in order from the band last.
func alertsAfter(last Band, after string, rs []Reading) []Reading {
	var out []Reading
	for i, r := range rs {
		if r.Date <= after {
			continue
		}
		if band, ok := NextAlert(last, rs[:i+1]); ok {
			last = band
			out = append(out, r)
		}
	}
	return out
}

// record stores alerts together and reports whether this call was the one that
// recorded the last of them.
func (a alerter) record(ctx context.Context, alerts []Reading) (bool, error) {
	var n int64
	err := pgx.BeginFunc(ctx, a.db, func(tx pgx.Tx) error {
		q := marketmooddb.New(tx)
		for _, r := range alerts {
			day, err := sessionDay(r.Date)
			if err != nil {
				return err
			}
			if n, err = q.InsertMoodAlert(ctx, marketmooddb.InsertMoodAlertParams{Source: SourceNorviq, SessionDate: day, Band: string(r.Band)}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	newest := alerts[len(alerts)-1]
	a.logger.Info("market_mood alerts recorded", "count", len(alerts), "date", newest.Date, "band", string(newest.Band))
	return n == 1, nil
}

// recipients are the devices of the users who opted in, in one language.
type recipients struct {
	language string
	devices  []push.Device
}

func (a alerter) recipients(ctx context.Context, q *marketmooddb.Queries) ([]recipients, error) {
	var out []recipients
	for _, language := range []string{marketbrief.LanguageEn, marketbrief.LanguagePtPT} {
		users, err := q.MoodSubscribers(ctx, language)
		if err != nil {
			return nil, err
		}
		if len(users) == 0 {
			continue
		}
		devices, err := a.push.Devices.ActiveForUsers(ctx, users)
		if err != nil {
			return nil, err
		}
		if len(devices) > 0 {
			out = append(out, recipients{language, devices})
		}
	}
	return out, nil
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
