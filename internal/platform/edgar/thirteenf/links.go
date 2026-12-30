package thirteenf

import (
	"cmp"
	"errors"
	"html"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

const host = "www.sec.gov"

var (
	hrefPattern = regexp.MustCompile(`(?i)href\s*=\s*["']([^"']+)["']`)
	// The two dates are the filing-date window the file covers.
	namePattern = regexp.MustCompile(`^(\d{2}[a-z]{3}\d{4})-(\d{2}[a-z]{3}\d{4})_form13f\.zip$`)
)

// Link is one data set on the SEC's download page.
type Link struct {
	// Name is the file name.
	Name string
	URL  string
}

// Links finds the data sets on the SEC's download page, newest first. Links to
// other hosts are ignored. A page without any is an error.
func Links(page []byte) ([]Link, error) {
	base := &url.URL{Scheme: "https", Host: host}
	// The page may list a file under both of the SEC's folders: the first
	// one counts, or a quarter would be read twice.
	ends := map[Link]time.Time{}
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
		name := path.Base(u.Path)
		if _, end, ok := window(name); ok && !seen[name] {
			seen[name] = true
			ends[Link{Name: name, URL: u.String()}] = end
		}
	}
	if len(ends) == 0 {
		return nil, errors.New("no 13F data sets on the page")
	}

	links := make([]Link, 0, len(ends))
	for link := range ends {
		links = append(links, link)
	}
	slices.SortFunc(links, func(a, b Link) int {
		return cmp.Or(ends[b].Compare(ends[a]), strings.Compare(a.Name, b.Name))
	})
	return links, nil
}

// Period is the quarter a data set mainly covers: the end of the calendar
// quarter holding the first month of its window. It is the zero time for a
// name without a window.
func Period(link Link) time.Time {
	start, _, ok := window(link.Name)
	if !ok {
		return time.Time{}
	}
	next := (start.Month()-1)/3*3 + 4
	// Day 0 is the last day of the month before.
	return time.Date(start.Year(), next, 0, 0, 0, 0, 0, time.UTC)
}

func window(name string) (start, end time.Time, ok bool) {
	match := namePattern.FindStringSubmatch(name)
	if match == nil {
		return start, end, false
	}
	start, startErr := time.Parse("02Jan2006", match[1])
	end, endErr := time.Parse("02Jan2006", match[2])
	return start, end, startErr == nil && endErr == nil
}
