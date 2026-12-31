// Package insiders reads what company insiders file with the SEC on Forms 3, 4
// and 5: who they are and which shares they traded. It never reads their
// addresses.
package insiders

import (
	"cmp"
	"slices"
	"time"
)

// Filing is one Form 4 or 5, or an amendment of one.
type Filing struct {
	Accession string
	// Form is 3, 3/A, 4, 4/A, 5 or 5/A.
	Form      string
	IssuerCIK int64
	FiledOn   time.Time
	// OriginalFiledOn is when the amended filing was made. Amendments only.
	OriginalFiledOn *time.Time
	// Plan10b51 says whether the filing is marked as trading under a 10b5-1
	// plan, which covers the whole filing. It is nil when that is unknown.
	Plan10b51 *bool
	// Owners are in the order of their numbers. The filer's own order is not
	// kept, because the quarterly file has none.
	Owners []Owner
	// Trades are the rows about shares themselves, not derivatives. There may
	// be none.
	Trades []Trade
}

// OwnersUncertain says whether the quarterly file can have given a title or a
// role of this filing to the wrong owner. Where an owner leaves one out, the
// file moves up those of the owners after it. Roles that are equal for all
// owners cannot have moved, and without titles none did. (*Daily).Filing reads
// both as filed.
func (f Filing) OwnersUncertain() bool {
	if len(f.Owners) < 2 {
		return false
	}
	first := f.Owners[0]
	return slices.ContainsFunc(f.Owners, func(o Owner) bool {
		return o.Title != "" || o.Officer != first.Officer || o.Director != first.Director || o.TenPercent != first.TenPercent
	})
}

func sortOwners(owners []Owner) {
	slices.SortStableFunc(owners, func(a, b Owner) int { return cmp.Compare(a.CIK, b.CIK) })
}

// Owner is a person or entity reporting in a filing. Name and Title are free
// text and may be empty.
type Owner struct {
	CIK         int64
	Name, Title string
	Officer     bool
	Director    bool
	TenPercent  bool
}

// Trade is one transaction row. The quarterly file rounds its amounts to 2
// decimals, so a price of 0 can be a rounded one.
type Trade struct {
	// Line numbers the trades of a filing from 1, in the order of the form.
	Line int
	On   time.Time
	// Code is the SEC's transaction code, such as P, S or A, kept as filed. It
	// can be empty.
	Code string
	// Security is the title of what was traded. The quarterly file cuts it at
	// 60 characters.
	Security string
	Shares   float64
	// Price is per share and After is the holding after the trade. Both are
	// nil when the filing leaves them out.
	Price, After *float64
	// Direct is false for shares held through someone or something else.
	Direct bool
	// Acquired is the filing's own mark: true for acquired, false for disposed
	// of. It can contradict the code, as on a sale marked as acquired.
	Acquired bool
}
