// Package analytics is a tiny self-hosted pageview collector: it cleans and stores pageviews
// and custom events in an append-only file and counts them into reports.
package analytics

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Limits on what one stored event keeps, in bytes.
const (
	MaxPathBytes      = 512 // longest path kept; longer paths are cut at a character boundary
	MaxReferrerBytes  = 253 // longest referrer host kept
	MaxUTMBytes       = 200 // longest UTM value kept
	MaxEventNameBytes = 64  // longest custom event name kept
)

// UTM holds the campaign parameters of a page's URL; "" when a parameter is absent.
type UTM struct {
	Source   string
	Medium   string
	Campaign string
	Content  string
	Term     string
}

// Event is one stored pageview or custom event: when it happened (Unix milliseconds, UTC),
// the page's path, the host of the page that linked to it ("" for direct visits), the page
// URL's UTM parameters, and the name of a custom event such as "signup" ("" for a pageview).
type Event struct {
	TsMs     int64
	Path     string
	Referrer string
	UTM      UTM
	Name     string
}

// ErrNotText is returned by LoadEvents when the store file is not UTF-8 text.
var ErrNotText = errors.New("the event store is not UTF-8 text")

// CleanField drops control characters (which include the tab and newline the store uses as
// separators) and cuts s to at most max bytes without splitting a character.
func CleanField(s string, max int) string {
	var b strings.Builder
	for _, c := range s {
		if c < 32 || c == 127 {
			continue
		}
		if b.Len()+utf8.RuneLen(c) > max {
			break
		}
		b.WriteRune(c)
	}
	return b.String()
}

// CleanPath is the path to store for a reported page: the part before any "?" or "#", or "/"
// when the result would not start with "/". Query strings are dropped so they never store
// personal data.
func CleanPath(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	path := CleanField(raw, MaxPathBytes)
	if !strings.HasPrefix(path, "/") {
		return "/"
	}
	return path
}

// UTMFrom reads the utm_source, utm_medium, utm_campaign, utm_content and utm_term values in
// the query string of raw, such as "/pricing?utm_source=news&ref=x". Other parameters and
// anything after "#" are ignored.
func UTMFrom(raw string) UTM {
	if h := strings.IndexByte(raw, '#'); h >= 0 {
		raw = raw[:h]
	}
	q := strings.IndexByte(raw, '?')
	if q < 0 {
		return UTM{}
	}
	pairs := parseForm(raw[q+1:])
	value := func(key string) string {
		v, _ := formValue(pairs, key)
		return CleanField(strings.TrimSpace(v), MaxUTMBytes)
	}
	return UTM{
		Source:   value("utm_source"),
		Medium:   value("utm_medium"),
		Campaign: value("utm_campaign"),
		Content:  value("utm_content"),
		Term:     value("utm_term"),
	}
}

// parseForm splits an application/x-www-form-urlencoded string into decoded key/value pairs,
// in order. "+" decodes to a space; a pair whose escapes do not decode is skipped.
func parseForm(q string) [][2]string {
	var out [][2]string
	for _, part := range strings.Split(q, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		key, err1 := url.QueryUnescape(k)
		val, err2 := url.QueryUnescape(v)
		if err1 != nil || err2 != nil {
			continue
		}
		out = append(out, [2]string{key, val})
	}
	return out
}

// formValue is the first value of key in pairs, and whether key is present.
func formValue(pairs [][2]string, key string) (string, bool) {
	for _, p := range pairs {
		if p[0] == key {
			return p[1], true
		}
	}
	return "", false
}

// ReferrerHost is the host of a referrer URL such as "https://news.example.com/item?id=1",
// lowercased and without "www.", port, user info, path or query. Anything that is not an
// http(s) URL gives "".
func ReferrerHost(raw string) string {
	s := strings.TrimSpace(raw)
	var rest string
	switch {
	case strings.HasPrefix(s, "https://"):
		rest = s[len("https://"):]
	case strings.HasPrefix(s, "http://"):
		rest = s[len("http://"):]
	default:
		return ""
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if at := strings.IndexByte(rest, '@'); at >= 0 {
		rest = rest[at+1:]
	}
	if colon := strings.IndexByte(rest, ':'); colon >= 0 {
		rest = rest[:colon]
	}
	host := make([]byte, 0, len(rest))
	for i := 0; i < len(rest); i++ {
		b := rest[i]
		switch {
		case b >= 'A' && b <= 'Z':
			host = append(host, b+32)
		case b >= 'a' && b <= 'z', b >= '0' && b <= '9', b == '.', b == '-':
			host = append(host, b)
		default:
			return ""
		}
	}
	bare := strings.TrimPrefix(string(host), "www.")
	if len(bare) > MaxReferrerBytes {
		return ""
	}
	return bare
}

// The fewest and most tab-separated fields a store line has. Lines written before a field was
// added have fewer; the missing trailing fields read as "".
const (
	minFields = 3
	maxFields = 9
)

// EncodeLine is the store's line for e:
// ts_ms<TAB>path<TAB>referrer<TAB>utm_source<TAB>utm_medium<TAB>utm_campaign<TAB>utm_content<TAB>utm_term<TAB>name<LF>.
func EncodeLine(e Event) string {
	u := e.UTM
	return fmt.Sprintf("%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
		e.TsMs, e.Path, e.Referrer, u.Source, u.Medium, u.Campaign, u.Content, u.Term, e.Name)
}

// ParseEvents reads the events in a store file's text, in file order. Lines that do not parse
// (for example a line cut short by a crash) are skipped.
func ParseEvents(text string) []Event {
	var out []Event
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		parts := strings.Split(line, "\t")
		if len(parts) < minFields || len(parts) > maxFields {
			continue
		}
		ts, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || ts < 0 || parts[0][0] == '+' || !strings.HasPrefix(parts[1], "/") {
			continue
		}
		field := func(i int) string {
			if i < len(parts) {
				return parts[i]
			}
			return ""
		}
		out = append(out, Event{
			TsMs:     ts,
			Path:     parts[1],
			Referrer: parts[2],
			UTM: UTM{
				Source:   field(3),
				Medium:   field(4),
				Campaign: field(5),
				Content:  field(6),
				Term:     field(7),
			},
			Name: field(8),
		})
	}
	return out
}

// AppendEvent appends e to the store file at path, creating the file when it is missing.
func AppendEvent(path string, e Event) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(EncodeLine(e)); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// LoadEvents reads every event in the store file at path; a missing file holds none. It
// returns ErrNotText when the file is not UTF-8 text.
func LoadEvents(path string) ([]Event, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, ErrNotText
	}
	return ParseEvents(string(data)), nil
}
