package marketbrief

import (
	"net/url"
	"sort"
	"strings"

	"norviq-api/internal/platform/ai"
)

// EditionSource is one source a kept item cites.
type EditionSource struct {
	URL         string `json:"url"`
	Title       string `json:"title,omitempty"`
	Publisher   string `json:"publisher"`
	PageAge     string `json:"pageAge,omitempty"`     // web results, opaque
	PublishedAt string `json:"publishedAt,omitempty"` // headlines, ISO 8601
	Via         string `json:"via"`                   // SourceViaWebSearch | SourceViaHeadline | SourceViaModel
}

// How a cited source was vouched for.
const (
	SourceViaWebSearch = "web_search"
	SourceViaHeadline  = "headline"
	SourceViaModel     = "model" // cited by a rung that reports no sources; not checked
)

// canonicalSourceURL is the comparison key of an https URL: lowercase host
// without "www.", no fragment, no utm_ query keys, the rest sorted, one
// trailing slash stripped from a non-root path. Anything else is not a
// source and returns false.
func canonicalSourceURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return "", false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Host), "www.")
	path := u.EscapedPath()
	if len(path) > 1 {
		path = strings.TrimSuffix(path, "/")
	}
	key := host + path
	var pairs []string
	for _, p := range strings.Split(u.RawQuery, "&") {
		if p == "" || strings.HasPrefix(p, "utm_") {
			continue
		}
		pairs = append(pairs, p)
	}
	if len(pairs) > 0 {
		sort.Strings(pairs)
		key += "?" + strings.Join(pairs, "&")
	}
	return key, true
}

// sourceIndex maps canonical URL keys to the sources the writer may cite.
type sourceIndex struct{ entries map[string]EditionSource }

// newSourceIndex lists the pages a web search returned and the headline
// URLs in FACTS. A page found by both keeps its web search entry.
func newSourceIndex(web []ai.WebSource, headlines []FactHeadline) *sourceIndex {
	x := &sourceIndex{entries: map[string]EditionSource{}}
	for _, w := range web {
		key, ok := canonicalSourceURL(w.URL)
		if !ok {
			continue
		}
		if _, dup := x.entries[key]; dup {
			continue
		}
		x.entries[key] = EditionSource{URL: w.URL, Title: w.Title, Publisher: hostOf(key), PageAge: w.PageAge, Via: SourceViaWebSearch}
	}
	for _, h := range headlines {
		if h.URL == nil {
			continue
		}
		key, ok := canonicalSourceURL(*h.URL)
		if !ok {
			continue
		}
		if _, dup := x.entries[key]; dup {
			continue
		}
		publisher := hostOf(key)
		if h.Source != nil && strings.TrimSpace(*h.Source) != "" {
			publisher = strings.TrimSpace(*h.Source)
		}
		x.entries[key] = EditionSource{URL: *h.URL, Title: h.Title, Publisher: publisher, PublishedAt: h.PublishedAt, Via: SourceViaHeadline}
	}
	return x
}

// lookup finds the listed source a cited URL names.
func (x *sourceIndex) lookup(raw string) (EditionSource, bool) {
	key, ok := canonicalSourceURL(raw)
	if !ok {
		return EditionSource{}, false
	}
	s, found := x.entries[key]
	return s, found
}

func hostOf(key string) string {
	host, _, _ := strings.Cut(key, "/")
	host, _, _ = strings.Cut(host, "?")
	return host
}

// editionSources lists what the kept items cite, de-duplicated by
// canonical URL, in item order. A nil index means the rung reported no
// sources, so each URL is recorded as the model's own claim. Nil when
// nothing is cited.
func editionSources(responses []Response, index *sourceIndex) []EditionSource {
	var out []EditionSource
	seen := map[string]bool{}
	for _, r := range responses {
		for _, it := range r.Items {
			if it.SourceURL == nil {
				continue
			}
			key, ok := canonicalSourceURL(*it.SourceURL)
			if !ok || seen[key] {
				continue
			}
			var s EditionSource
			if index != nil {
				found, listed := index.lookup(*it.SourceURL)
				if !listed {
					continue
				}
				s = found
			} else {
				s = EditionSource{URL: *it.SourceURL, Publisher: hostOf(key), Via: SourceViaModel}
			}
			seen[key] = true
			out = append(out, s)
		}
	}
	return out
}
