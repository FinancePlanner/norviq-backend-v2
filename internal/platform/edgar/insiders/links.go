package insiders

import (
	"cmp"
	"errors"
	"html"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const host = "www.sec.gov"

var (
	hrefPattern = regexp.MustCompile(`(?i)href\s*=\s*["']([^"']+)["']`)
	namePattern = regexp.MustCompile(`^(\d{4})q([1-4])_form345\.zip$`)
)

// Link is one quarter's data set on the SEC's download page.
type Link struct {
	URL string
	// Year and Quarter say when its filings were made.
	Year, Quarter int
}

// Links finds the data sets on the SEC's download page, oldest first. Links to
// other hosts are ignored. A page without any is an error.
func Links(page []byte) ([]Link, error) {
	base := &url.URL{Scheme: "https", Host: host}
	var links []Link
	// The page lists a file more than once, and may do so under both of the
	// SEC's folders: the first one counts, or a quarter would be read twice.
	seen := map[string]bool{}
	for _, match := range hrefPattern.FindAllSubmatch(page, -1) {
		ref, err := url.Parse(strings.TrimSpace(html.UnescapeString(string(match[1]))))
		if err != nil {
			continue
		}
		u := base.ResolveReference(ref)
		if !strings.EqualFold(u.Host, host) {
			continue
		}
		u.Scheme, u.Host, u.User = base.Scheme, host, nil
		name := namePattern.FindStringSubmatch(path.Base(u.Path))
		if len(name) == 0 || seen[name[0]] {
			continue
		}
		seen[name[0]] = true
		// Both are digits, so Atoi cannot fail.
		year, _ := strconv.Atoi(name[1])
		quarter, _ := strconv.Atoi(name[2])
		links = append(links, Link{URL: u.String(), Year: year, Quarter: quarter})
	}
	if len(links) == 0 {
		return nil, errors.New("no insider data sets on the page")
	}
	slices.SortFunc(links, func(a, b Link) int {
		return cmp.Or(cmp.Compare(a.Year, b.Year), cmp.Compare(a.Quarter, b.Quarter))
	})
	return links, nil
}
