package cadence

import (
	"testing"

	"github.com/google/uuid"
)

func TestParseAllowlist(t *testing.T) {
	id, other := uuid.New(), uuid.New()
	for _, c := range []struct {
		name, raw         string
		wantID, wantOther bool
		wantInvalid       int
	}{
		{"unset", "", true, true, 0},
		{"blank", "  ", true, true, 0},
		{"one", id.String(), true, false, 0},
		{"spaces and empty entries", " " + id.String() + " ,, ", true, false, 0},
		{"one bad entry", id.String() + ",nope", true, false, 1},
		{"only a bad entry admits nobody", "nope", false, false, 1},
		{"only separators admit nobody", ",", false, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, invalid := parseAllowlist(c.raw)
			if got := a.allows(id); got != c.wantID {
				t.Errorf("allows(id) = %v, want %v", got, c.wantID)
			}
			if got := a.allows(other); got != c.wantOther {
				t.Errorf("allows(other) = %v, want %v", got, c.wantOther)
			}
			if invalid != c.wantInvalid {
				t.Errorf("invalid = %d, want %d", invalid, c.wantInvalid)
			}
		})
	}
}
