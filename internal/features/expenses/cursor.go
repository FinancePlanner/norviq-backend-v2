package expenses

import (
	"encoding/base64"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/store/expensesdb"

	"github.com/google/uuid"
)

// expenseCursor is the place of an expense in the list: newest day first, then
// the one added last, then the id. It holds the values themselves, so it still
// works when that expense is edited or deleted between two pages.
type expenseCursor struct {
	day time.Time
	// createdAt is the Unix epoch for the old rows without one, as in the query.
	createdAt time.Time
	id        uuid.UUID
}

const expenseCursorVersion = "v1"

func cursorAt(e *expensesdb.Expense) *expenseCursor {
	created := time.Unix(0, 0)
	if e.CreatedAt != nil {
		created = *e.CreatedAt
	}
	return &expenseCursor{day: e.OccurredOn, createdAt: created, id: e.ID}
}

func (c *expenseCursor) encode() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strings.Join([]string{
		expenseCursorVersion,
		c.day.Format(time.DateOnly),
		strconv.FormatInt(c.createdAt.UnixMicro(), 10),
		c.id.String(),
	}, "|")))
}

// parseExpenseCursor is nil for anything encode did not write.
func parseExpenseCursor(raw string) *expenseCursor {
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil
	}
	parts := strings.Split(string(data), "|")
	if len(parts) != 4 || parts[0] != expenseCursorVersion {
		return nil
	}
	day, err := time.Parse(time.DateOnly, parts[1])
	if err != nil {
		return nil
	}
	micros, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return nil
	}
	id, err := uuid.Parse(parts[3])
	if err != nil {
		return nil
	}
	return &expenseCursor{day: day, createdAt: time.UnixMicro(micros), id: id}
}
