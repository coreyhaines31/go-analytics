package analytics

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// 2026-12-24 is day 20811 since 1970-01-01.
const dec24 int64 = 20_811

func at(day, hour int64, path, referrer string) Event {
	return Event{TsMs: day*DayMs + hour*3_600_000, Path: path, Referrer: referrer}
}

func ptr(s string) *string { return &s }

func TestDaysConvertBothWays(t *testing.T) {
	d, err := ParseDay("2026-12-24")
	if err != nil || d != dec24 {
		t.Fatalf("ParseDay = %d, %v; want %d", d, err, dec24)
	}
	if got := FormatDay(dec24); got != "2026-12-24" {
		t.Errorf("FormatDay = %q", got)
	}
	if got := DayOf(dec24*DayMs + DayMs - 1); got != dec24 {
		t.Errorf("DayOf last ms = %d", got)
	}
	// Times before 1970 round down to the earlier day.
	if got := DayOf(-1); got != -1 {
		t.Errorf("DayOf(-1) = %d, want -1", got)
	}
	if got := FormatDay(-1); got != "1969-12-31" {
		t.Errorf("FormatDay(-1) = %q", got)
	}
}

func TestTheDefaultRangeIsTheLast30Days(t *testing.T) {
	r, err := ResolveRange(nil, nil, dec24)
	if err != nil || r != (Range{FirstDay: dec24 - 29, LastDay: dec24}) {
		t.Errorf("ResolveRange = %+v, %v", r, err)
	}
	r, err = ResolveRange(nil, ptr("2026-12-01"), dec24)
	if err != nil || r != (Range{FirstDay: dec24 - 23 - 29, LastDay: dec24 - 23}) {
		t.Errorf("ResolveRange with only to = %+v, %v", r, err)
	}
	// 366 days is allowed; 367 is not.
	if _, err := ResolveRange(ptr("2025-12-24"), ptr("2026-12-24"), dec24); err != nil {
		t.Errorf("366-day range refused: %v", err)
	}
}

func TestBadRangesAreRefused(t *testing.T) {
	cases := []struct {
		from, to *string
		reason   string
	}{
		{ptr("2026-12-25"), ptr("2026-12-24"), "from must not be after to"},
		{ptr("12/24/2026"), nil, "dates must look like 2026-12-26"},
		{ptr(""), nil, "dates must look like 2026-12-26"},
		{nil, ptr("2026-02-30"), "dates must look like 2026-12-26"},
		{ptr("2024-01-01"), ptr("2026-01-01"), "a report covers at most 366 days"},
		{ptr("2025-12-23"), ptr("2026-12-24"), "a report covers at most 366 days"},
	}
	for _, c := range cases {
		_, err := ResolveRange(c.from, c.to, dec24)
		var bad *BadRangeError
		if !errors.As(err, &bad) || bad.Reason != c.reason {
			t.Errorf("ResolveRange(%v, %v) err = %v, want %q", c.from, c.to, err, c.reason)
		}
	}
}

func TestTheReportCountsOnlyEventsInsideTheRange(t *testing.T) {
	events := []Event{
		at(dec24-1, 23, "/too-early", ""),
		at(dec24, 0, "/", "news.test"),
		at(dec24, 9, "/pricing", ""),
		at(dec24, 10, "/", "news.test"),
		at(dec24+1, 8, "/blog", "search.test"),
		at(dec24+1, 9, "/", ""),
		at(dec24+2, 0, "/too-late", "news.test"),
	}
	r := BuildReport(events, Range{FirstDay: dec24, LastDay: dec24 + 1})
	if r.From != "2026-12-24" || r.To != "2026-12-25" || r.Pageviews != 5 {
		t.Errorf("report header = %s %s %d", r.From, r.To, r.Pageviews)
	}
	wantDays := []DayCount{{"2026-12-24", 3}, {"2026-12-25", 2}}
	if !reflect.DeepEqual(r.Days, wantDays) {
		t.Errorf("Days = %+v", r.Days)
	}
	// Most views first; the tie between /blog and /pricing sorts by path.
	wantPages := []PageCount{{"/", 3}, {"/blog", 1}, {"/pricing", 1}}
	if !reflect.DeepEqual(r.TopPages, wantPages) {
		t.Errorf("TopPages = %+v", r.TopPages)
	}
	wantRefs := []ReferrerCount{{"news.test", 2}, {"search.test", 1}}
	if !reflect.DeepEqual(r.TopReferrers, wantRefs) {
		t.Errorf("TopReferrers = %+v", r.TopReferrers)
	}
}

func TestTheReportListsAtMostTenOfEach(t *testing.T) {
	var events []Event
	// /p0 gets 12 views, /p1 11, ..., /p11 1, so /p10 and /p11 fall off the list.
	for i := range 12 {
		for range 12 - i {
			events = append(events, at(dec24, 1, fmt.Sprintf("/p%d", i), ""))
		}
	}
	r := BuildReport(events, Range{FirstDay: dec24, LastDay: dec24})
	if len(r.TopPages) != TopN || r.TopPages[0] != (PageCount{"/p0", 12}) || r.TopPages[9] != (PageCount{"/p9", 3}) {
		t.Errorf("TopPages = %+v", r.TopPages)
	}
}

func fromCampaign(day int64, path, campaign string) Event {
	return Event{TsMs: day * DayMs, Path: path, UTM: UTM{Source: "news", Campaign: campaign}}
}

func TestTheReportRanksUTMCampaignsByPageviews(t *testing.T) {
	events := []Event{
		fromCampaign(dec24, "/", "spring"),
		fromCampaign(dec24, "/sale", "winter"),
		fromCampaign(dec24, "/", "winter"),
		fromCampaign(dec24-1, "/", "spring"),
		fromCampaign(dec24-1, "/", "spring"),
		at(dec24, 2, "/", ""),
		// A custom event from a campaign is not a campaign pageview.
		{TsMs: dec24 * DayMs, Path: "/", UTM: UTM{Campaign: "spring"}, Name: "signup"},
	}
	r := BuildReport(events, Range{FirstDay: dec24, LastDay: dec24})
	if r.Pageviews != 4 {
		t.Errorf("Pageviews = %d, want 4", r.Pageviews)
	}
	want := []CampaignCount{{"winter", 2}, {"spring", 1}}
	if !reflect.DeepEqual(r.TopCampaigns, want) {
		t.Errorf("TopCampaigns = %+v", r.TopCampaigns)
	}
	page := RenderHTML(r, "")
	if !strings.Contains(page, "<h2>Top campaigns</h2>\n<table>\n<tr><td>winter</td><td class=n>2</td>") {
		t.Errorf("campaign table missing:\n%s", page)
	}
	if !strings.Contains(page, `<tr><td>spring</td><td class=n>1</td><td class=bar><span style="width:50%"></span></td></tr>`) {
		t.Errorf("campaign bar not scaled to the top count:\n%s", page)
	}
}

func TestAnEmptyReportSaysSo(t *testing.T) {
	r := BuildReport(nil, Range{FirstDay: dec24, LastDay: dec24})
	page := RenderHTML(r, "")
	for _, want := range []string{
		"<p class=empty>No pageviews in this range.</p>",
		"<p class=empty>No referrers in this range.</p>",
		"<p class=empty>No UTM campaigns in this range.</p>",
		"<p class=empty>No custom events in this range.</p>",
		`<tr><td>2026-12-24</td><td class=n>0</td><td class=bar><span style="width:0%"></span></td></tr>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("empty report lacks %q", want)
		}
	}
}

func TestTheHTMLReportEscapesStoredText(t *testing.T) {
	events := []Event{at(dec24, 1, "/<script>alert(1)</script>", "")}
	page := RenderHTML(BuildReport(events, Range{FirstDay: dec24, LastDay: dec24}), "")
	if !strings.Contains(page, "/&lt;script&gt;alert(1)&lt;/script&gt;") || strings.Contains(page, "<script>") {
		t.Errorf("stored text not escaped:\n%s", page)
	}
}

func TestTheHTMLReportCarriesTheToken(t *testing.T) {
	r := BuildReport(nil, Range{FirstDay: dec24, LastDay: dec24})
	page := RenderHTML(r, `a&b "c"`)
	if !strings.Contains(page, `<input type=hidden name=token value="a&amp;b &quot;c&quot;">`) {
		t.Errorf("hidden token field missing:\n%s", page)
	}
	if !strings.Contains(page, `<a href="api/report?from=2026-12-24&amp;to=2026-12-24&amp;token=a%26b%20%22c%22">JSON</a>`) {
		t.Errorf("JSON link lacks the encoded token:\n%s", page)
	}
}
