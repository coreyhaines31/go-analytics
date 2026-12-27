package analytics

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReferrerKeepsOnlyTheHost(t *testing.T) {
	cases := map[string]string{
		"https://WWW.News.Example.com:443/item?id=1": "news.example.com",
		"http://user@blog.test/a":                    "blog.test",
		"android-app://com.x":                        "",
		"":                                           "",
		"  https://example.test#frag":                "example.test",
		"https://bad host.test/":                     "",
		"https://" + strings.Repeat("a", 254) + "/":  "",
	}
	for in, want := range cases {
		if got := ReferrerHost(in); got != want {
			t.Errorf("ReferrerHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPathsDropQueriesAndFragments(t *testing.T) {
	cases := map[string]string{
		"/pricing?utm_source=x#top": "/pricing",
		"pricing":                   "/",
		"/a\tb\nc":                  "/abc",
		"/docs#x?y":                 "/docs",
		"":                          "/",
	}
	for in, want := range cases {
		if got := CleanPath(in); got != want {
			t.Errorf("CleanPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanFieldCutsAtACharacterBoundary(t *testing.T) {
	// "é" is two bytes, so a 3-byte limit keeps "aé" and drops the next "é".
	if got := CleanField("aéé", 3); got != "aé" {
		t.Errorf("CleanField = %q, want %q", got, "aé")
	}
	if got := CleanField("a\x7fb\x00c", 10); got != "abc" {
		t.Errorf("CleanField = %q, want %q", got, "abc")
	}
	long := "/" + strings.Repeat("x", 600)
	if got := CleanPath(long); len(got) != MaxPathBytes {
		t.Errorf("CleanPath kept %d bytes, want %d", len(got), MaxPathBytes)
	}
}

func TestUTMValuesComeFromTheQueryAndNothingElseDoes(t *testing.T) {
	u := UTMFrom("/p?ref=x&utm_source=News+Letter&utm_medium=email&utm_campaign=%E2%9C%93%20winter&utm_term=a%09b#utm_content=no")
	want := UTM{Source: "News Letter", Medium: "email", Campaign: "✓ winter", Content: "", Term: "ab"}
	if u != want {
		t.Errorf("UTMFrom = %+v, want %+v", u, want)
	}
	if u := UTMFrom("/p#x?utm_source=hash"); u != (UTM{}) {
		t.Errorf("UTMFrom after a fragment = %+v, want none", u)
	}
	if u := UTMFrom("/p?email=ada@example.com"); u != (UTM{}) {
		t.Errorf("UTMFrom without utm = %+v, want none", u)
	}
	// The first value wins, and a semicolon is part of a value.
	if u := UTMFrom("/p?utm_source=a;b&utm_source=c"); u.Source != "a;b" {
		t.Errorf("UTMFrom source = %q, want %q", u.Source, "a;b")
	}
}

func TestStoreLinesRoundTripAndSkipJunk(t *testing.T) {
	a := Event{TsMs: 1_766_793_600_000, Path: "/"}
	b := Event{
		TsMs:     1_766_880_000_000,
		Path:     "/blog/hello",
		Referrer: "news.test",
		UTM:      UTM{Source: "news", Campaign: "winter", Term: "boots"},
	}
	c := Event{TsMs: 1_766_880_000_001, Path: "/pricing", Name: "signup"}
	text := EncodeLine(a) + "garbage\n12\t/x\n" + EncodeLine(b) + "-5\t/y\t\n+7\t/z\t\n1\t/\t\t\t\t\t\t\t\t\textra\n" + EncodeLine(c)
	if got := ParseEvents(text); !reflect.DeepEqual(got, []Event{a, b, c}) {
		t.Errorf("ParseEvents = %+v", got)
	}
}

func TestLinesWrittenBeforeUTMColumnsStillLoad(t *testing.T) {
	got := ParseEvents("1766793600000\t/pricing\tnews.test\r\n")
	want := []Event{{TsMs: 1_766_793_600_000, Path: "/pricing", Referrer: "news.test"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseEvents = %+v, want %+v", got, want)
	}
}

func TestAppendAndLoadUseOneFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.tsv")
	events, err := LoadEvents(path)
	if err != nil || len(events) != 0 {
		t.Fatalf("LoadEvents of a missing file = %v, %v; want none", events, err)
	}
	e := Event{TsMs: 5, Path: "/a", Referrer: "r.test", UTM: UTM{Campaign: "c"}, Name: "n"}
	for range 2 {
		if err := AppendEvent(path, e); err != nil {
			t.Fatal(err)
		}
	}
	events, err = LoadEvents(path)
	if err != nil || !reflect.DeepEqual(events, []Event{e, e}) {
		t.Fatalf("LoadEvents = %+v, %v", events, err)
	}
	if err := os.WriteFile(path, []byte("1\t/\t\xff\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadEvents(path); !errors.Is(err, ErrNotText) {
		t.Errorf("LoadEvents of binary data: err = %v, want ErrNotText", err)
	}
}
