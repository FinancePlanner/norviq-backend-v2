package expenses

import (
	"encoding/base64"
	"testing"
	"time"

	"norviq-api/internal/store/expensesdb"

	"github.com/google/uuid"
)

func TestExpenseCursorRoundTrip(t *testing.T) {
	created := time.Date(2026, 2, 2, 10, 0, 0, 123456000, time.UTC)
	day := time.Date(2026, 2, 2, 0, 0, 0, 0, time.UTC)
	for name, e := range map[string]expensesdb.Expense{
		"created":         {ID: uuid.New(), OccurredOn: day, CreatedAt: &created},
		"no created time": {ID: uuid.New(), OccurredOn: day},
	} {
		want := cursorAt(&e)
		got := parseExpenseCursor(want.encode())
		if got == nil || !got.day.Equal(want.day) || !got.createdAt.Equal(want.createdAt) || got.id != want.id {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
	}
}

func TestExpenseCursorRejectsOtherText(t *testing.T) {
	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	id := uuid.NewString()
	for _, raw := range []string{
		"", "2026-02-02T00:00:00.000Z", "not a cursor", encode("v1|2026-02-02"),
		encode("v2|2026-02-02|0|" + id), encode("v1|2026-02-31|0|" + id),
		encode("v1|2026-02-02|soon|" + id), encode("v1|2026-02-02|0|someone"),
	} {
		if c := parseExpenseCursor(raw); c != nil {
			t.Errorf("%q: %+v", raw, c)
		}
	}
}
