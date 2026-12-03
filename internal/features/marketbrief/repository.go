package marketbrief

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"norviq-api/internal/store/marketbriefdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Repository is MarketBriefRepository.
type Repository interface {
	Exists(ctx context.Context, tradingDate, slot string) (bool, error)
	// Save writes all languages of one slot in one transaction: a reader
	// never sees en without pt-PT. edition may be nil; when set, Save
	// stamps its Revision.
	Save(ctx context.Context, briefs []Response, model string, generatedAt time.Time, edition *Edition) error
	// Delete moves a slot's rows into the revision history, so the next
	// Save writes the following revision.
	Delete(ctx context.Context, tradingDate, slot string) error
	// Edition is the slot's structured market data, nil for a legacy brief
	// or a slot that does not exist.
	Edition(ctx context.Context, tradingDate, slot string) (*Edition, error)
	// Snapshot reads a brief, its edition, revision and content hash in one
	// statement, so they always belong to the same revision. nil when the
	// slot has no row in that language. A legacy row has no stored hash, so
	// one is computed from its payload.
	Snapshot(ctx context.Context, tradingDate, slot, language string) (*Snapshot, error)
	Latest(ctx context.Context, language string) (*Response, error)
	Find(ctx context.Context, tradingDate, slot, language string) (*Response, error)
	// Previous is the brief stored just before (tradingDate, slot) in this
	// language: the same day's morning behind an evening, otherwise the
	// latest earlier day.
	Previous(ctx context.Context, tradingDate, slot, language string) (*Ref, error)
}

// DBRepository is DatabaseMarketBriefRepository.
type DBRepository struct{ DB *pgxpool.Pool }

func (r DBRepository) q() *marketbriefdb.Queries { return marketbriefdb.New(r.DB) }

// Exists implements Repository.
func (r DBRepository) Exists(ctx context.Context, tradingDate, slot string) (bool, error) {
	n, err := r.q().CountMarketBriefSlot(ctx, marketbriefdb.CountMarketBriefSlotParams{TradingDate: tradingDate, Slot: slot})
	return n > 0, err
}

// Save implements Repository.
func (r DBRepository) Save(ctx context.Context, briefs []Response, model string, generatedAt time.Time, edition *Edition) error {
	rows := make([]marketbriefdb.InsertMarketBriefParams, 0, len(briefs))
	payloads := make([]string, 0, len(briefs))
	for i := range briefs {
		b := &briefs[i]
		if b.TradingDate == nil || b.Slot == nil {
			return errIncompleteBrief
		}
		payload, err := encodePayload(*b)
		if err != nil {
			return err
		}
		payloads = append(payloads, payload)
		rows = append(rows, marketbriefdb.InsertMarketBriefParams{
			ID: uuid.New(), TradingDate: *b.TradingDate, Slot: *b.Slot, Language: b.Language,
			Payload: payload, Model: model, Degraded: b.Degraded, GeneratedAt: generatedAt,
		})
	}
	if len(rows) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) error {
		q := marketbriefdb.New(tx)
		revision, err := q.NextMarketBriefRevision(ctx, marketbriefdb.NextMarketBriefRevisionParams{
			TradingDate: rows[0].TradingDate, Slot: rows[0].Slot,
		})
		if err != nil {
			return err
		}
		var stored *Edition
		if edition != nil {
			e := *edition
			e.Revision = int(revision)
			stored = &e
		}
		raw, err := editionJSON(stored)
		if err != nil {
			return err
		}
		hash := contentHash(payloads, raw)
		for i := range rows {
			rows[i].CreatedAt = time.Now()
			rows[i].Revision = revision
			rows[i].ContentHash = &hash
			rows[i].Edition = raw
			if err := q.InsertMarketBrief(ctx, rows[i]); err != nil {
				return err
			}
		}
		return nil
	})
}

// Delete implements Repository.
func (r DBRepository) Delete(ctx context.Context, tradingDate, slot string) error {
	return pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) error {
		q := marketbriefdb.New(tx)
		if err := q.ArchiveMarketBriefSlot(ctx, marketbriefdb.ArchiveMarketBriefSlotParams{
			ArchivedAt: time.Now(), TradingDate: tradingDate, Slot: slot,
		}); err != nil {
			return err
		}
		return q.DeleteMarketBriefSlot(ctx, marketbriefdb.DeleteMarketBriefSlotParams{TradingDate: tradingDate, Slot: slot})
	})
}

// Edition implements Repository.
func (r DBRepository) Edition(ctx context.Context, tradingDate, slot string) (*Edition, error) {
	row, err := r.q().MarketBriefEdition(ctx, marketbriefdb.MarketBriefEditionParams{TradingDate: tradingDate, Slot: slot})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeEdition(row.Edition), nil
}

// Snapshot is one revision of a brief as stored.
type Snapshot struct {
	Response
	Edition     *Edition
	Revision    int
	ContentHash string
}

// Snapshot implements Repository.
func (r DBRepository) Snapshot(ctx context.Context, tradingDate, slot, language string) (*Snapshot, error) {
	row, err := r.q().MarketBriefSnapshot(ctx, marketbriefdb.MarketBriefSnapshotParams{TradingDate: tradingDate, Slot: slot, Language: language})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	resp, err := decodePayload(row.Payload)
	if err != nil {
		return nil, err
	}
	hash := ""
	if row.ContentHash != nil {
		hash = *row.ContentHash
	}
	if hash == "" {
		sum := sha256.Sum256([]byte(row.Payload))
		hash = hex.EncodeToString(sum[:])[:16]
	}
	return &Snapshot{Response: resp, Edition: decodeEdition(row.Edition), Revision: int(row.Revision), ContentHash: hash}, nil
}

// Latest implements Repository: by trading day, not by write time, so a
// --replace run never makes an old brief the current card. Same day:
// "evening" sorts before "morning", and evening is the later brief.
func (r DBRepository) Latest(ctx context.Context, language string) (*Response, error) {
	row, err := r.q().LatestMarketBrief(ctx, language)
	return decodeRow(row, err)
}

// Find implements Repository.
func (r DBRepository) Find(ctx context.Context, tradingDate, slot, language string) (*Response, error) {
	row, err := r.q().FindMarketBrief(ctx, marketbriefdb.FindMarketBriefParams{TradingDate: tradingDate, Slot: slot, Language: language})
	return decodeRow(row, err)
}

func decodeRow(row marketbriefdb.MarketBrief, err error) (*Response, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	resp, err := decodePayload(row.Payload)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// Previous implements Repository.
func (r DBRepository) Previous(ctx context.Context, tradingDate, slot, language string) (*Ref, error) {
	q := r.q()
	var found *Ref
	if slot == SlotEvening {
		row, err := q.MarketBriefOnDay(ctx, marketbriefdb.MarketBriefOnDayParams{Language: language, TradingDate: tradingDate, Slot: SlotMorning})
		switch {
		case err == nil:
			found = &Ref{Slot: row.Slot, TradingDate: row.TradingDate}
		case !errors.Is(err, pgx.ErrNoRows):
			return nil, err
		}
	}
	if found == nil {
		row, err := q.MarketBriefBeforeDay(ctx, marketbriefdb.MarketBriefBeforeDayParams{Language: language, TradingDate: tradingDate})
		switch {
		case err == nil:
			found = &Ref{Slot: row.Slot, TradingDate: row.TradingDate}
		case !errors.Is(err, pgx.ErrNoRows):
			return nil, err
		}
	}
	if found == nil || !validSlot(found.Slot) {
		return nil, nil
	}
	return found, nil
}

// isConstraintFailure is DatabaseError.isConstraintFailure: any integrity
// constraint violation (SQLSTATE class 23).
func isConstraintFailure(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && len(pgErr.Code) == 5 && pgErr.Code[:2] == "23"
}
