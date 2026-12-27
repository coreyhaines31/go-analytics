package analytics

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// 2026-12-26T12:00:00Z in Unix milliseconds.
const noonMs int64 = 1_798_286_400_000

const firefox = "Mozilla/5.0 (X11; Linux x86_64; rv:121.0) Gecko/20100101 Firefox/121.0"

type app struct {
	t       *testing.T
	handler http.Handler
	data    string
}

func newApp(t *testing.T, token string) *app {
	t.Helper()
	data := filepath.Join(t.TempDir(), "events.tsv")
	h := NewHandler(Config{
		DataPath:    data,
		ReportToken: token,
		Now:         func() time.Time { return time.UnixMilli(noonMs) },
	})
	return &app{t: t, handler: h, data: data}
}

// call sends one request to the handler. headers are "Name: value" lines.
func (a *app) call(method, target, body string, headers ...string) *httptest.ResponseRecorder {
	a.t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for _, h := range headers {
		k, v, _ := strings.Cut(h, ": ")
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	a.handler.ServeHTTP(w, req)
	return w
}

func (a *app) stored() string {
	a.t.Helper()
	b, err := os.ReadFile(a.data)
	if err != nil {
		a.t.Fatalf("reading the store: %v", err)
	}
	return string(b)
}

func (a *app) exists() bool {
	_, err := os.Stat(a.data)
	return err == nil
}

func (a *app) report(target string) Report {
	a.t.Helper()
	w := a.call("GET", target, "")
	if w.Code != 200 {
		a.t.Fatalf("GET %s = %d: %s", target, w.Code, w.Body)
	}
	var r Report
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		a.t.Fatalf("decoding the report: %v", err)
	}
	return r
}

func TestIngestStoresACleanedPageview(t *testing.T) {
	a := newApp(t, "")
	beacon := `{"p":"/pricing?utm_source=mail","r":"https://www.News.test/item?id=7","t":1798286399000}`
	w := a.call("POST", "/e", beacon, "Content-Type: text/plain")
	if w.Code != 204 || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST /e = %d %v", w.Code, w.Header())
	}
	// A browser clock days off is replaced by the server's.
	if w := a.call("POST", "/e", `{"p":"/","t":5}`); w.Code != 204 {
		t.Fatalf("POST /e = %d", w.Code)
	}
	want := "1798286399000\t/pricing\tnews.test\tmail\t\t\t\t\t\n1798286400000\t/\t\t\t\t\t\t\t\n"
	if got := a.stored(); got != want {
		t.Errorf("stored %q, want %q", got, want)
	}
}

func TestIngestKeepsUTMParametersAndDropsTheRestOfTheQuery(t *testing.T) {
	a := newApp(t, "")
	beacon := `{"p":"/sale?email=ada%40example.com&utm_source=news&utm_medium=email&utm_campaign=winter&utm_content=hero&utm_term=boots&gclid=abc"}`
	if w := a.call("POST", "/e", beacon); w.Code != 204 {
		t.Fatalf("POST /e = %d", w.Code)
	}
	stored := a.stored()
	if stored != "1798286400000\t/sale\t\tnews\temail\twinter\thero\tboots\t\n" || strings.Contains(stored, "ada") || strings.Contains(stored, "abc") {
		t.Errorf("stored %q", stored)
	}
	body := a.call("GET", "/api/report", "").Body.String()
	if !strings.Contains(body, `"top_campaigns":[{"campaign":"winter","pageviews":1}]`) {
		t.Errorf("report lacks the campaign: %s", body)
	}
}

func TestUserAgentsOfCrawlersAndHTTPToolsLookLikeBots(t *testing.T) {
	bots := []string{
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
		"Mozilla/5.0 (compatible; YandexSpider/3.0)",
		"CCBot/2.0 (https://commoncrawl.org/faq/)",
		"Mozilla/5.0 (compatible; Yahoo! Slurp)",
		"curl/8.5.0",
		"Wget/1.21.4",
		"python-requests/2.31.0",
		"Python-urllib/3.12",
		"Go-http-client/1.1",
		"Scrapy/2.11 (+https://scrapy.org)",
	}
	for _, ua := range bots {
		if !LooksLikeBot(ua) {
			t.Errorf("LooksLikeBot(%q) = false", ua)
		}
	}
	browsers := []string{
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.2 Safari/605.1.15",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:121.0) Gecko/20100101 Firefox/121.0",
		"",
	}
	for _, ua := range browsers {
		if LooksLikeBot(ua) {
			t.Errorf("LooksLikeBot(%q) = true", ua)
		}
	}
}

func TestIngestIgnoresBotsAndNeverStoresTheUserAgent(t *testing.T) {
	a := newApp(t, "")
	if w := a.call("POST", "/e", `{"p":"/bot"}`, "User-Agent: Mozilla/5.0 (compatible; bingbot/2.0)"); w.Code != 204 {
		t.Fatalf("bot POST /e = %d", w.Code)
	}
	if w := a.call("POST", "/e", `{"p":"/script"}`, "User-Agent: python-requests/2.31.0"); w.Code != 204 {
		t.Fatalf("script POST /e = %d", w.Code)
	}
	if a.exists() {
		t.Fatal("a bot's pageview was stored")
	}
	if w := a.call("POST", "/e", `{"p":"/human"}`, "User-Agent: "+firefox); w.Code != 204 {
		t.Fatalf("browser POST /e = %d", w.Code)
	}
	if got := a.stored(); got != "1798286400000\t/human\t\t\t\t\t\t\t\n" {
		t.Errorf("stored %q", got)
	}
}

func TestCustomEventsAreStoredByNameAndCountedApartFromPageviews(t *testing.T) {
	a := newApp(t, "")
	for _, b := range []string{
		`{"p":"/pricing"}`,
		`{"n":" signup ","p":"/pricing"}`,
		`{"n":"signup","p":"/"}`,
		`{"n":"download\tpdf","p":"/docs"}`,
		`{"n":"` + strings.Repeat("x", 70) + `","p":"/"}`,
	} {
		if w := a.call("POST", "/e", b); w.Code != 204 {
			t.Fatalf("POST /e %s = %d", b, w.Code)
		}
	}
	if !strings.Contains(a.stored(), "1798286400000\t/pricing\t\t\t\t\t\t\tsignup\n") {
		t.Errorf("stored %q", a.stored())
	}
	r := a.report("/api/report")
	if r.Pageviews != 1 || !reflect.DeepEqual(r.TopPages, []PageCount{{"/pricing", 1}}) {
		t.Errorf("pageviews %d, pages %+v", r.Pageviews, r.TopPages)
	}
	want := []EventCount{{"signup", 2}, {"downloadpdf", 1}, {strings.Repeat("x", MaxEventNameBytes), 1}}
	if !reflect.DeepEqual(r.Events, want) {
		t.Errorf("events %+v", r.Events)
	}
	if page := a.call("GET", "/report", "").Body.String(); !strings.Contains(page, "<td>signup</td><td class=n>2</td>") {
		t.Errorf("HTML report lacks the events table:\n%s", page)
	}
}

func TestIngestRefusesBodiesThatAreNotPageviews(t *testing.T) {
	a := newApp(t, "")
	for _, b := range []string{"not json", `{"r":"https://x.test/"}`, `{"p":null}`, `{"p":5}`, `{"p":"/"} {}`, "{\"p\":\"/\xff\"}", ""} {
		w := a.call("POST", "/e", b)
		if w.Code != 400 || !strings.Contains(w.Body.String(), `"error":`) {
			t.Errorf("POST /e %q = %d %s", b, w.Code, w.Body)
		}
	}
	if w := a.call("POST", "/e", `{"p":"/`+strings.Repeat("a", MaxBeaconBytes)+`"}`); w.Code != 413 {
		t.Errorf("oversized POST /e = %d, want 413", w.Code)
	}
	if w := a.call("GET", "/e", ""); w.Code != 405 {
		t.Errorf("GET /e = %d, want 405", w.Code)
	}
	if a.exists() {
		t.Error("a refused body was stored")
	}
}

func TestIngestReportsAStoreThatCannotBeWritten(t *testing.T) {
	h := NewHandler(Config{DataPath: t.TempDir(), Now: func() time.Time { return time.UnixMilli(noonMs) }})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/e", strings.NewReader(`{"p":"/"}`)))
	if w.Code != 500 || !strings.Contains(w.Body.String(), "could not store the event: ") {
		t.Errorf("POST /e to a directory = %d %s", w.Code, w.Body)
	}
}

func TestTheJSONReportCoversTheRequestedDays(t *testing.T) {
	a := newApp(t, "")
	// Older history goes straight into the store; ingest would re-stamp it with today.
	for _, e := range []Event{{TsMs: noonMs - 2*DayMs, Path: "/old"}, {TsMs: noonMs - DayMs, Path: "/"}} {
		if err := AppendEvent(a.data, e); err != nil {
			t.Fatal(err)
		}
	}
	a.call("POST", "/e", `{"p":"/"}`)
	a.call("POST", "/e", `{"p":"/blog"}`)
	w := a.call("GET", "/api/report?from=2026-12-25&to=2026-12-26", "")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /api/report = %d %v", w.Code, w.Header())
	}
	r := a.report("/api/report?from=2026-12-25&to=2026-12-26")
	want := Report{
		From:         "2026-12-25",
		To:           "2026-12-26",
		Pageviews:    3,
		Days:         []DayCount{{"2026-12-25", 1}, {"2026-12-26", 2}},
		TopPages:     []PageCount{{"/", 2}, {"/blog", 1}},
		TopReferrers: []ReferrerCount{},
		TopCampaigns: []CampaignCount{},
		Events:       []EventCount{},
	}
	if !reflect.DeepEqual(r, want) {
		t.Errorf("report %+v", r)
	}
	// The default range is the last 30 days, ending today.
	if r := a.report("/api/report"); r.From != "2026-11-27" || r.To != "2026-12-26" || len(r.Days) != 30 || r.Pageviews != 4 {
		t.Errorf("default report %s..%s, %d days, %d pageviews", r.From, r.To, len(r.Days), r.Pageviews)
	}
	for _, q := range []string{"from=2026-12-27&to=2026-12-26", "from=yesterday", "from=", "from=2024-01-01&to=2026-01-01"} {
		if w := a.call("GET", "/api/report?"+q, ""); w.Code != 400 || !strings.Contains(w.Body.String(), `"error":`) {
			t.Errorf("GET /api/report?%s = %d %s", q, w.Code, w.Body)
		}
	}
}

func TestEmptyListsAreJSONArrays(t *testing.T) {
	a := newApp(t, "")
	body := a.call("GET", "/api/report?from=2026-12-26&to=2026-12-26", "").Body.String()
	want := `{"from":"2026-12-26","to":"2026-12-26","pageviews":0,"days":[{"date":"2026-12-26","pageviews":0}],"top_pages":[],"top_referrers":[],"top_campaigns":[],"events":[]}` + "\n"
	if body != want {
		t.Errorf("body %s", body)
	}
}

func TestAStoreThatIsNotTextFailsTheReport(t *testing.T) {
	a := newApp(t, "")
	if err := os.WriteFile(a.data, []byte{0xff, 0xfe, '\n'}, 0o644); err != nil {
		t.Fatal(err)
	}
	w := a.call("GET", "/api/report", "")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "the event store is not UTF-8 text") {
		t.Errorf("GET /api/report = %d %s", w.Code, w.Body)
	}
}

func TestTheHTMLReportAndSnippetAreServed(t *testing.T) {
	a := newApp(t, "")
	a.call("POST", "/e", `{"p":"/hello"}`)
	page := a.call("GET", "/report", "")
	if page.Code != 200 || !strings.HasPrefix(page.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET /report = %d %v", page.Code, page.Header())
	}
	if !strings.Contains(page.Body.String(), "<td>/hello</td><td class=n>1</td>") {
		t.Errorf("HTML report lacks /hello:\n%s", page.Body)
	}
	js := a.call("GET", "/a.js", "")
	body := js.Body.String()
	if js.Code != 200 || !strings.HasPrefix(js.Header().Get("Content-Type"), "text/javascript") || js.Header().Get("Cache-Control") != "public, max-age=3600" {
		t.Fatalf("GET /a.js = %d %v", js.Code, js.Header())
	}
	if !strings.Contains(body, "sendBeacon") || !strings.Contains(body, "window.goAnalytics") || strings.Contains(body, "cookie") || strings.Contains(body, "Storage") {
		t.Errorf("unexpected snippet:\n%s", body)
	}
	if w := a.call("GET", "/", ""); w.Code != 302 || w.Header().Get("Location") != "/report" {
		t.Errorf("GET / = %d %v", w.Code, w.Header())
	}
	if w := a.call("GET", "/nope", ""); w.Code != 404 {
		t.Errorf("GET /nope = %d, want 404", w.Code)
	}
}

func TestAConfiguredTokenGuardsTheReports(t *testing.T) {
	a := newApp(t, "s3cret")
	cases := []struct {
		target string
		header []string
		want   int
	}{
		{"/api/report", nil, 401},
		{"/api/report?token=nope", nil, 401},
		{"/api/report?token=s3cret", nil, 200},
		{"/report", nil, 401},
		{"/report", []string{"Authorization: Bearer s3cret"}, 200},
		{"/api/report", []string{"Authorization: bearer s3cret"}, 200},
		{"/api/report", []string{"Authorization: Bearer wrong"}, 401},
		{"/api/report?token=s3cret", []string{"Authorization: Bearer wrong"}, 401},
	}
	for _, c := range cases {
		w := a.call("GET", c.target, "", c.header...)
		if w.Code != c.want {
			t.Errorf("GET %s %v = %d, want %d", c.target, c.header, w.Code, c.want)
		}
		if c.want == 401 && !strings.Contains(w.Body.String(), `"error":"missing or wrong token"`) {
			t.Errorf("401 body %s", w.Body)
		}
	}
	// The date form keeps the token so the next range still loads.
	page := a.call("GET", "/report?token=s3cret", "").Body.String()
	if !strings.Contains(page, `<input type=hidden name=token value="s3cret">`) {
		t.Errorf("HTML report lacks the token field:\n%s", page)
	}
	// Ingest stays open so any page can report a view.
	if w := a.call("POST", "/e", `{"p":"/"}`); w.Code != 204 {
		t.Errorf("POST /e with a token configured = %d", w.Code)
	}
}

// TestOverLoopback runs the collector on a real server at 127.0.0.1:0 and talks to it with
// an HTTP client, the way a browser and a report reader would.
func TestOverLoopback(t *testing.T) {
	data := filepath.Join(t.TempDir(), "events.tsv")
	srv := httptest.NewServer(NewHandler(Config{DataPath: data, ReportToken: "tok"}))
	defer srv.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	do := func(method, path, body, ua string, header ...string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("User-Agent", ua)
		if len(header) == 2 {
			req.Header.Set(header[0], header[1])
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, js := do("GET", "/a.js", "", firefox); code != 200 || !strings.Contains(js, `new URL(s.src).origin + "/e"`) {
		t.Fatalf("GET /a.js = %d", code)
	}
	if code, _ := do("POST", "/e", `{"p":"/?utm_campaign=launch","r":"https://search.test/q"}`, firefox); code != 204 {
		t.Fatalf("POST /e = %d", code)
	}
	if code, _ := do("POST", "/e", `{"p":"/docs","n":"download"}`, firefox); code != 204 {
		t.Fatalf("POST /e event = %d", code)
	}
	// Go's own client says Go-http-client, so it counts as a bot.
	if code, _ := do("POST", "/e", `{"p":"/scripted"}`, "Go-http-client/1.1"); code != 204 {
		t.Fatalf("POST /e as a script = %d", code)
	}
	if code, _ := do("GET", "/api/report", "", firefox); code != 401 {
		t.Errorf("unauthorized report = %d", code)
	}
	code, body := do("GET", "/api/report", "", firefox, "Authorization", "Bearer tok")
	var r Report
	if code != 200 || json.Unmarshal([]byte(body), &r) != nil {
		t.Fatalf("GET /api/report = %d %s", code, body)
	}
	if r.Pageviews != 1 || r.TopPages[0] != (PageCount{"/", 1}) || r.TopReferrers[0] != (ReferrerCount{"search.test", 1}) ||
		r.TopCampaigns[0] != (CampaignCount{"launch", 1}) || r.Events[0] != (EventCount{"download", 1}) {
		t.Errorf("report %+v", r)
	}
	if code, page := do("GET", "/report?token=tok", "", firefox); code != 200 || !strings.Contains(page, "<td>search.test</td>") {
		t.Errorf("GET /report = %d", code)
	}
	if code, _ := do("GET", "/", "", firefox); code != 302 {
		t.Errorf("GET / = %d", code)
	}
}
