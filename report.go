package analytics

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	// DayMs is the number of milliseconds in one UTC day.
	DayMs int64 = 86_400_000
	// MaxRangeDays is the most days one report may cover.
	MaxRangeDays = 366
	// TopN is how many top pages, referrers, campaigns and event names a report lists.
	TopN = 10
)

// Range is an inclusive range of UTC days, as day numbers from 1970-01-01.
type Range struct {
	FirstDay int64
	LastDay  int64
}

// BadRangeError says why a requested date range was refused.
type BadRangeError struct {
	Reason string
}

func (e *BadRangeError) Error() string { return e.Reason }

// DayCount is the number of pageviews on one UTC day.
type DayCount struct {
	Date      string `json:"date"`
	Pageviews uint64 `json:"pageviews"`
}

// PageCount is the number of pageviews of one path.
type PageCount struct {
	Path      string `json:"path"`
	Pageviews uint64 `json:"pageviews"`
}

// ReferrerCount is the number of pageviews referred by one host.
type ReferrerCount struct {
	Referrer  string `json:"referrer"`
	Pageviews uint64 `json:"pageviews"`
}

// CampaignCount is the number of pageviews with one utm_campaign value.
type CampaignCount struct {
	Campaign  string `json:"campaign"`
	Pageviews uint64 `json:"pageviews"`
}

// EventCount is the number of custom events with one name.
type EventCount struct {
	Name  string `json:"name"`
	Count uint64 `json:"count"`
}

// Report counts the pageviews in a date range: the total, one count per day (including empty
// days), and the most viewed pages, referring hosts and utm_campaign values, most views first.
// Custom events are counted apart, by name, most frequent first.
type Report struct {
	From         string          `json:"from"`
	To           string          `json:"to"`
	Pageviews    uint64          `json:"pageviews"`
	Days         []DayCount      `json:"days"`
	TopPages     []PageCount     `json:"top_pages"`
	TopReferrers []ReferrerCount `json:"top_referrers"`
	TopCampaigns []CampaignCount `json:"top_campaigns"`
	Events       []EventCount    `json:"events"`
}

// DayOf is the UTC day number of a Unix millisecond timestamp.
func DayOf(tsMs int64) int64 {
	if tsMs >= 0 {
		return tsMs / DayMs
	}
	return (tsMs - DayMs + 1) / DayMs
}

// FormatDay is "YYYY-MM-DD" for a UTC day number.
func FormatDay(day int64) string {
	return time.UnixMilli(day * DayMs).UTC().Format(time.DateOnly)
}

// ParseDay is the UTC day number of a "YYYY-MM-DD" date.
func ParseDay(s string) (int64, error) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return 0, &BadRangeError{Reason: "dates must look like 2026-12-26"}
	}
	return DayOf(t.UnixMilli()), nil
}

// ResolveRange is the range a report covers. A missing to is today; a missing from is 29 days
// before to, so the default is the last 30 days. It fails when from is after to or the range
// is longer than MaxRangeDays. A nil pointer means the parameter is absent.
func ResolveRange(from, to *string, today int64) (Range, error) {
	last := today
	if to != nil {
		d, err := ParseDay(*to)
		if err != nil {
			return Range{}, err
		}
		last = d
	}
	first := last - 29
	if from != nil {
		d, err := ParseDay(*from)
		if err != nil {
			return Range{}, err
		}
		first = d
	}
	if first > last {
		return Range{}, &BadRangeError{Reason: "from must not be after to"}
	}
	if last-first+1 > MaxRangeDays {
		return Range{}, &BadRangeError{Reason: "a report covers at most 366 days"}
	}
	return Range{FirstDay: first, LastDay: last}, nil
}

type keyCount struct {
	key string
	n   uint64
}

// counter counts views per key.
type counter map[string]uint64

// top is the TopN keys with the most views, most first; ties sort by key so reports are stable.
func (c counter) top() []keyCount {
	all := make([]keyCount, 0, len(c))
	for k, n := range c {
		all = append(all, keyCount{k, n})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].n != all[j].n {
			return all[i].n > all[j].n
		}
		return all[i].key < all[j].key
	})
	if len(all) > TopN {
		all = all[:TopN]
	}
	return all
}

// BuildReport counts the events that fall inside r.
func BuildReport(events []Event, r Range) Report {
	span := r.LastDay - r.FirstDay + 1
	perDay := make([]uint64, span)
	var total uint64
	pages, refs, campaigns, names := counter{}, counter{}, counter{}, counter{}
	for _, e := range events {
		day := DayOf(e.TsMs)
		if day < r.FirstDay || day > r.LastDay {
			continue
		}
		if e.Name != "" {
			names[e.Name]++
			continue
		}
		perDay[day-r.FirstDay]++
		total++
		pages[e.Path]++
		if e.Referrer != "" {
			refs[e.Referrer]++
		}
		if e.UTM.Campaign != "" {
			campaigns[e.UTM.Campaign]++
		}
	}
	rep := Report{
		From:         FormatDay(r.FirstDay),
		To:           FormatDay(r.LastDay),
		Pageviews:    total,
		Days:         make([]DayCount, 0, span),
		TopPages:     []PageCount{},
		TopReferrers: []ReferrerCount{},
		TopCampaigns: []CampaignCount{},
		Events:       []EventCount{},
	}
	for i, n := range perDay {
		rep.Days = append(rep.Days, DayCount{Date: FormatDay(r.FirstDay + int64(i)), Pageviews: n})
	}
	for _, x := range pages.top() {
		rep.TopPages = append(rep.TopPages, PageCount{Path: x.key, Pageviews: x.n})
	}
	for _, x := range refs.top() {
		rep.TopReferrers = append(rep.TopReferrers, ReferrerCount{Referrer: x.key, Pageviews: x.n})
	}
	for _, x := range campaigns.top() {
		rep.TopCampaigns = append(rep.TopCampaigns, CampaignCount{Campaign: x.key, Pageviews: x.n})
	}
	for _, x := range names.top() {
		rep.Events = append(rep.Events, EventCount{Name: x.key, Count: x.n})
	}
	return rep
}

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")

// EscapeHTML escapes &, <, >, " and ' for HTML text and attribute values.
func EscapeHTML(s string) string { return htmlEscaper.Replace(s) }

// encodeComponent percent-encodes every byte of s except the unreserved characters
// A-Z a-z 0-9 - . _ ~, for use as one query parameter value.
func encodeComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

// barRow is one table row with a proportional bar; most is the largest count in the table.
func barRow(b *strings.Builder, label string, n, most uint64) {
	var pct uint64
	if most > 0 {
		pct = n * 100 / most
	}
	fmt.Fprintf(b, "<tr><td>%s</td><td class=n>%d</td><td class=bar><span style=\"width:%d%%\"></span></td></tr>\n", EscapeHTML(label), n, pct)
}

type row struct {
	label string
	n     uint64
}

func table(b *strings.Builder, title, empty string, rows []row) {
	b.WriteString("<h2>" + title + "</h2>\n")
	if len(rows) == 0 {
		b.WriteString("<p class=empty>" + empty + "</p>\n")
		return
	}
	b.WriteString("<table>\n")
	for _, r := range rows {
		barRow(b, r.label, r.n, rows[0].n)
	}
	b.WriteString("</table>\n")
}

// RenderHTML renders the report as a self-contained HTML page with a date picker form. It
// loads no scripts, fonts or images. A non-empty token is carried into the form and the JSON
// link.
func RenderHTML(r Report, token string) string {
	tokenQuery := ""
	if token != "" {
		tokenQuery = "&token=" + encodeComponent(token)
	}
	var b strings.Builder
	b.WriteString("<!doctype html>\n<html lang=en><head><meta charset=utf-8>")
	b.WriteString("<meta name=viewport content=\"width=device-width,initial-scale=1\">")
	b.WriteString("<title>Pageviews " + r.From + " to " + r.To + "</title><style>")
	b.WriteString("body{font:15px/1.5 system-ui,sans-serif;max-width:52rem;margin:2rem auto;padding:0 1rem;color:#1d1d1f}")
	b.WriteString("h1{font-size:1.4rem}h2{font-size:1.05rem;margin-top:2rem}table{width:100%;border-collapse:collapse}")
	b.WriteString("td{padding:.25rem .5rem;border-bottom:1px solid #eee;vertical-align:middle}td.n{text-align:right;width:5rem}")
	b.WriteString("td.bar{width:40%}td.bar span{display:block;height:.6rem;background:#c0392b;border-radius:2px}")
	b.WriteString(".total{font-size:2rem;font-weight:600}form{display:flex;gap:.5rem;align-items:end;flex-wrap:wrap}")
	b.WriteString("label{display:flex;flex-direction:column;font-size:.85rem}.empty{color:#888}")
	b.WriteString("</style></head><body>\n<h1>Pageviews</h1>\n")
	b.WriteString("<form method=get action=\"\"><label>From<input type=date name=from value=\"" + EscapeHTML(r.From) + "\"></label>")
	b.WriteString("<label>To<input type=date name=to value=\"" + EscapeHTML(r.To) + "\"></label>")
	if token != "" {
		b.WriteString("<input type=hidden name=token value=\"" + EscapeHTML(token) + "\">")
	}
	b.WriteString("<button>Show</button>")
	b.WriteString(" <a href=\"api/report?from=" + r.From + "&amp;to=" + r.To + EscapeHTML(tokenQuery) + "\">JSON</a></form>\n")
	fmt.Fprintf(&b, "<p><span class=total>%d</span> pageviews from %s to %s (UTC)</p>\n", r.Pageviews, r.From, r.To)

	var rows []row
	for _, p := range r.TopPages {
		rows = append(rows, row{p.Path, p.Pageviews})
	}
	table(&b, "Top pages", "No pageviews in this range.", rows)
	rows = nil
	for _, x := range r.TopReferrers {
		rows = append(rows, row{x.Referrer, x.Pageviews})
	}
	table(&b, "Top referrers", "No referrers in this range.", rows)
	rows = nil
	for _, x := range r.TopCampaigns {
		rows = append(rows, row{x.Campaign, x.Pageviews})
	}
	table(&b, "Top campaigns", "No UTM campaigns in this range.", rows)
	rows = nil
	for _, x := range r.Events {
		rows = append(rows, row{x.Name, x.Count})
	}
	table(&b, "Events", "No custom events in this range.", rows)

	b.WriteString("<h2>By day</h2>\n<table>\n")
	var maxDay uint64
	for _, d := range r.Days {
		maxDay = max(maxDay, d.Pageviews)
	}
	for _, d := range r.Days {
		barRow(&b, d.Date, d.Pageviews, maxDay)
	}
	b.WriteString("</table>\n</body></html>\n")
	return b.String()
}
