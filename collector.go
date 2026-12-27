package analytics

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// MaxBeaconBytes is the largest pageview body accepted, in bytes.
const MaxBeaconBytes = 4096

// MaxClockSkewMs is how far a browser's clock may be from the server's before the server's
// time is used, in milliseconds (one day).
const MaxClockSkewMs int64 = 86_400_000

// Snippet is the script a site includes with
// <script defer src="https://stats.example.com/a.js"></script>. It posts the path and the
// referrer of each page view to /e on the server it was loaded from, including
// history.pushState navigations. It sets no cookies and stores nothing in the browser.
// Referrers from the same site are sent as "". Of the page's query string, only the UTM
// parameters are sent. goAnalytics.track("signup") records a custom event.
const Snippet = `(function () {
  var s = document.currentScript;
  if (!s) return;
  var url = new URL(s.src).origin + "/e";
  var keys = ["utm_source", "utm_medium", "utm_campaign", "utm_content", "utm_term"];
  var last = null;
  var first = true;
  function utm() {
    var q = new URLSearchParams(location.search), out = [];
    keys.forEach(function (k) { var v = q.get(k); if (v) out.push(k + "=" + encodeURIComponent(v)); });
    return out.length ? "?" + out.join("&") : "";
  }
  function send() {
    var p = location.pathname;
    if (p === last) return;
    last = p;
    var r = first ? document.referrer : "";
    first = false;
    try { if (r && new URL(r).host === location.host) r = ""; } catch (e) { r = ""; }
    post({ p: p + utm(), r: r, t: Date.now() });
  }
  function post(data) {
    var body = JSON.stringify(data);
    if (navigator.sendBeacon && navigator.sendBeacon(url, body)) return;
    fetch(url, { method: "POST", body: body, keepalive: true, mode: "no-cors" });
  }
  window.goAnalytics = {
    track: function (name) {
      if (typeof name === "string" && name) post({ n: name, p: location.pathname + utm(), t: Date.now() });
    }
  };
  send();
  var push = history.pushState;
  history.pushState = function () { push.apply(this, arguments); send(); };
  addEventListener("popstate", send);
})();
`

// Config says where events are stored and, when ReportToken is not empty, the token the
// report pages require. Now is the server's clock; nil means time.Now.
type Config struct {
	DataPath    string
	ReportToken string
	Now         func() time.Time
}

// Beacon is one pageview or custom event as the snippet sends it: path, referrer URL, the
// browser's Unix time in ms, and a custom event's name ("" or absent for a pageview).
type Beacon struct {
	P string
	R string
	T int64
	N string
}

// EventFrom is the event to store for b, received at server time nowMs. The browser's time is
// kept when it is within MaxClockSkewMs of the server's; otherwise the server's time is used.
func EventFrom(b Beacon, nowMs int64) Event {
	skew := b.T - nowMs
	if skew < 0 {
		skew = -skew
	}
	ts := nowMs
	if b.T > 0 && skew <= MaxClockSkewMs {
		ts = b.T
	}
	return Event{
		TsMs:     ts,
		Path:     CleanPath(b.P),
		Referrer: ReferrerHost(b.R),
		UTM:      UTMFrom(b.P),
		Name:     CleanField(strings.TrimSpace(b.N), MaxEventNameBytes),
	}
}

var botMarkers = []string{"bot", "spider", "crawl", "slurp", "curl", "wget", "python-requests", "python-urllib", "go-http-client", "scrapy"}

// LooksLikeBot reports whether a User-Agent looks like a crawler, bot or scripted HTTP client
// rather than a browser: it contains, ignoring case, a piece that common crawlers and HTTP
// tools send.
func LooksLikeBot(userAgent string) bool {
	ua := strings.ToLower(userAgent)
	for _, m := range botMarkers {
		if strings.Contains(ua, m) {
			return true
		}
	}
	return false
}

// decodeBeacon reads a beacon from a JSON object. "p" is required; "r", "t" and "n" are
// optional.
func decodeBeacon(body []byte) (Beacon, bool) {
	var raw struct {
		P *string `json:"p"`
		R string  `json:"r"`
		T int64   `json:"t"`
		N string  `json:"n"`
	}
	if !utf8.Valid(body) || json.Unmarshal(body, &raw) != nil || raw.P == nil {
		return Beacon{}, false
	}
	return Beacon{P: *raw.P, R: raw.R, T: raw.T, N: raw.N}, true
}

// collector is the analytics server: it serves the snippet, stores pageviews and answers
// reports.
type collector struct {
	cfg Config
	mu  sync.Mutex // serializes appends to the store file
}

// NewHandler returns the collector's HTTP handler:
//
//	GET  /a.js        the snippet
//	POST /e           stores one pageview, or a custom event when "n" is set; answers 204
//	GET  /api/report  the report as JSON
//	GET  /report      the report as an HTML page
//	GET  /            redirects to /report
func NewHandler(cfg Config) http.Handler {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	c := &collector{cfg: cfg}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /a.js", c.snippet)
	mux.HandleFunc("POST /e", c.ingest)
	mux.HandleFunc("GET /api/report", c.report)
	mux.HandleFunc("GET /report", c.report)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/report")
		w.WriteHeader(http.StatusFound)
	})
	return mux
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		http.Error(w, "could not encode the response", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(buf.Bytes())
}

func noContent(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (c *collector) snippet(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	io.WriteString(w, Snippet)
}

func (c *collector) ingest(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxBeaconBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "could not read the request body")
		return
	}
	if len(body) > MaxBeaconBytes {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	// Bots get the same answer as browsers, but nothing is stored, the user agent included.
	if LooksLikeBot(r.UserAgent()) {
		noContent(w)
		return
	}
	beacon, ok := decodeBeacon(body)
	if !ok {
		writeError(w, http.StatusBadRequest, `expected JSON like {"p":"/pricing","r":""}`)
		return
	}
	e := EventFrom(beacon, c.cfg.Now().UnixMilli())
	c.mu.Lock()
	err = AppendEvent(c.cfg.DataPath, e)
	c.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not store the event: "+errorKind(err))
		return
	}
	noContent(w)
}

// errorKind is a short description of a file error without the path, such as
// "permission denied".
func errorKind(err error) string {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return err.Error()
		}
		err = next
	}
}

// authorized reports whether r may read reports: always when no token is configured, else
// when it sends the token as "Authorization: Bearer <token>" or a token query parameter.
func (c *collector) authorized(r *http.Request, pairs [][2]string) bool {
	want := c.cfg.ReportToken
	if want == "" {
		return true
	}
	got, ok := bearer(r)
	if !ok {
		got, _ = formValue(pairs, "token")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// bearer is the token of an "Authorization: Bearer <token>" header.
func bearer(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return strings.TrimSpace(token), true
}

func (c *collector) report(w http.ResponseWriter, r *http.Request) {
	pairs := parseForm(r.URL.RawQuery)
	if !c.authorized(r, pairs) {
		writeError(w, http.StatusUnauthorized, "missing or wrong token")
		return
	}
	param := func(key string) *string {
		if v, ok := formValue(pairs, key); ok {
			return &v
		}
		return nil
	}
	rng, err := ResolveRange(param("from"), param("to"), DayOf(c.cfg.Now().UnixMilli()))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	events, err := LoadEvents(c.cfg.DataPath)
	if errors.Is(err, ErrNotText) {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the event store: "+errorKind(err))
		return
	}
	rep := BuildReport(events, rng)
	if r.URL.Path == "/api/report" {
		writeJSON(w, http.StatusOK, rep)
		return
	}
	token, _ := formValue(pairs, "token")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, RenderHTML(rep, token))
}
