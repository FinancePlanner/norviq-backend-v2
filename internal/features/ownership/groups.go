package ownership

// GroupOf names the group a manager's holdings are counted under, so that one
// firm filing through several CIKs is one holder. cik has no leading zeros.
// Both results are empty when the manager stands alone.
func GroupOf(cik string) (key, name string) {
	switch cik {
	// The first is the filer for the whole firm up to Q4 2025; the rest are the
	// parts that file on their own. 1730578, Vanguard Capital Wealth Advisors,
	// is an unrelated firm.
	case "102909",
		"2100119", "2100121", "933478", "1811242", "1680208", "1550100", "947529", "1767306":
		return "vanguard", "Vanguard"
	}
	return "", ""
}
