# go-analytics

A tiny self-hosted pageview collector, written in Go. One small binary serves a JavaScript snippet, stores pageviews and named custom events in a local file, and shows a report of pageviews, top pages, top referrers, top UTM campaigns and event counts for any date range, as JSON or a plain HTML page.

This is the Go version of [blood-analytics](https://github.com/coreyhaines31/blood-analytics), with the same routes, storage format, report and settings. There is also a Rust version, [`rust-analytics`](https://github.com/coreyhaines31/rust-analytics).

It is an open-source marketing primitive: no accounts, no hosted service, no database, no third-party scripts.

## What it collects, and what it doesn't

Each pageview stores the time, the page's path, the host of the referring site, and the page URL's UTM parameters (`utm_source`, `utm_medium`, `utm_campaign`, `utm_content` and `utm_term`). A custom event also stores its name.

- **No cookies.** The server never sends `Set-Cookie`, and the snippet uses no cookies, `localStorage` or `sessionStorage`.
- **No query strings beyond UTM parameters.** `/pricing?email=ada@example.com&utm_source=news` is stored as `/pricing` with `utm_source` `news`. The snippet sends only the UTM parameters, and the server drops any other parameter it receives.
- **No full referrer URLs.** `https://news.ycombinator.com/item?id=1` is stored as `news.ycombinator.com`. Links within your own site count as direct visits.
- **No IP addresses or user agents.** The server reads the `User-Agent` header only to drop bots, and never stores it. Nothing identifies a visitor, so there are no unique-visitor counts.
- **Nothing leaves your server.** The binary makes no outbound requests.

## Build

You need Go 1.24 or newer. There are no dependencies outside the Go standard library.

```sh
git clone https://github.com/coreyhaines31/go-analytics && cd go-analytics
go test ./...
go build -o analytics ./cmd/analytics
```

Or install the binary into `$(go env GOPATH)/bin`:

```sh
go install github.com/coreyhaines31/go-analytics/cmd/analytics@latest
```

## Run

```sh
./analytics
# analytics: listening on http://127.0.0.1:8787, storing events in analytics-events.tsv
# analytics: snippet at /a.js, report at /report
```

Settings come from environment variables:

| Variable | Default | Meaning |
|---|---|---|
| `ANALYTICS_PORT` | `8787` | Port to listen on |
| `ANALYTICS_BIND` | `127.0.0.1` | `127.0.0.1` for this machine only, `0.0.0.0` for every interface |
| `ANALYTICS_DATA` | `analytics-events.tsv` | The event file. It is created on the first pageview |
| `ANALYTICS_REPORT_TOKEN` | unset | When set, the reports require this token |

For example, to listen on every interface on port 9000 with a report token:

```sh
ANALYTICS_BIND=0.0.0.0 ANALYTICS_PORT=9000 ANALYTICS_DATA=/var/lib/analytics/events.tsv \
  ANALYTICS_REPORT_TOKEN=change-me ./analytics
```

The server stops cleanly on Ctrl-C or `SIGTERM` and exits with code 0. It exits with code 2 when a setting is invalid (a port outside 1 to 65535, a bind address other than the two above, or an empty `ANALYTICS_DATA`), and with code 1 when it cannot listen, for example because the port is taken.

It speaks plain HTTP, so put it behind a reverse proxy such as Caddy or nginx for HTTPS, for example at `https://stats.example.com`.

## Add it to a site

```html
<script defer src="https://stats.example.com/a.js"></script>
```

The snippet sends one pageview when the page loads and one for each `history.pushState` or back/forward navigation, so single-page apps work too. It posts to `/e` on the server it was loaded from, using `navigator.sendBeacon`.

To record a custom event, such as a signup or a download, call `goAnalytics.track` with its name:

```html
<button onclick="goAnalytics.track('signup')">Sign up</button>
```

A server can record one without the snippet: `POST /e` with `{"n": "signup", "p": "/pricing"}`. Event names are kept up to 64 bytes. Events count separately from pageviews.

```sh
curl -X POST -H 'User-Agent: my-backend' -d '{"n":"signup","p":"/pricing"}' http://127.0.0.1:8787/e
```

Set a `User-Agent` like this: curl's own, `curl/8.x`, counts as a bot and is dropped.

## Read the report

- **HTML:** open `https://stats.example.com/report`. Pick a range with the date fields.
- **JSON:** `GET /api/report?from=2026-12-01&to=2026-12-26`

```sh
curl 'http://127.0.0.1:8787/api/report?from=2026-12-25&to=2026-12-26'
curl -H 'Authorization: Bearer change-me' http://127.0.0.1:8787/api/report
```

`from` and `to` are inclusive UTC dates. Without them the report covers the last 30 days. A range can span up to 366 days. A bad range answers `400` with `{"error": "..."}`.

```json
{
  "from": "2026-12-25",
  "to": "2026-12-26",
  "pageviews": 3,
  "days": [
    { "date": "2026-12-25", "pageviews": 1 },
    { "date": "2026-12-26", "pageviews": 2 }
  ],
  "top_pages": [
    { "path": "/", "pageviews": 2 },
    { "path": "/blog", "pageviews": 1 }
  ],
  "top_referrers": [
    { "referrer": "news.ycombinator.com", "pageviews": 1 }
  ],
  "top_campaigns": [
    { "campaign": "winter-sale", "pageviews": 1 }
  ],
  "events": [
    { "name": "signup", "count": 2 }
  ]
}
```

Top pages, referrers and campaigns list up to 10 entries each, counting pageviews only. `top_campaigns` groups pageviews by `utm_campaign`. `events` lists up to 10 custom event names, most frequent first. Ties sort by name.

If `ANALYTICS_REPORT_TOKEN` is set, send the token as `Authorization: Bearer <token>` or add `?token=<token>` to the report URL. A wrong or missing token answers `401`. Ingest stays open so any page can report a view. Without a token, anyone who can reach the server can read the reports.

## Endpoints

| Method and path | What it does |
|---|---|
| `GET /a.js` | The snippet |
| `POST /e` | Stores one pageview, or a custom event when `n` is set. Body: `{"p": "/path?utm_source=x", "r": "referrer URL", "t": unix_ms, "n": "signup"}`; `r`, `t` and `n` are optional. Answers `204`, `400` for a body that isn't such JSON, or `413` for a body over 4096 bytes |
| `GET /api/report` | The report as JSON |
| `GET /report` | The report as an HTML page |
| `GET /` | Redirects to `/report` |

Other paths answer `404`, and other methods on these paths answer `405`.

The server keeps the browser's timestamp when it is within a day of its own clock, and uses its own time otherwise.

`POST /e` also answers `204`, but stores nothing, when the `User-Agent` contains `bot`, `spider`, `crawl`, `slurp`, `curl`, `wget`, `python-requests`, `python-urllib`, `go-http-client` or `scrapy`, ignoring case.

## Storage

Events go to one append-only, tab-separated file, one line per pageview or custom event. The fields are the time, path, referrer host, `utm_source`, `utm_medium`, `utm_campaign`, `utm_content`, `utm_term` and event name (empty for a pageview):

```text
1798310186007	/pricing	news.ycombinator.com	news	email	winter-sale			
1798310190112	/pricing							signup
```

The format is the same as blood-analytics, so either version can read the other's file. Lines with only the first three fields, written by early versions, still load. Back it up by copying the file. Delete lines to delete data. Lines that don't parse are skipped.

## Limits of v1

- Each report reads the whole event file, which is fine for small and medium sites (a million pageviews is roughly 50 MB).
- Days are UTC.
- Bot filtering matches a short list of User-Agent markers. Bots that pretend to be browsers still count, though most bots don't run JavaScript.
- One process writes the file; don't run two servers on the same file.
- No HTTPS of its own; use a reverse proxy.

## Code

| Path | Contents |
|---|---|
| `cmd/analytics/main.go` | Reads settings and starts the server |
| `collector.go` | The snippet and the HTTP routes |
| `store.go` | Cleaning, encoding and appending events |
| `report.go` | Date ranges, counting, and the HTML page |
| `*_test.go` | Unit tests, and end-to-end tests over a loopback server at `127.0.0.1:0` |

The root package, `github.com/coreyhaines31/go-analytics`, can also be used as a library: `analytics.NewHandler(analytics.Config{DataPath: "events.tsv"})` returns an `http.Handler` you can mount in your own server.

## Related

This is a small self-hosted collector. For hosted web analytics and revenue attribution, see [Headstream](https://headstream.app). If you want a tag manager that keeps tracking scripts outside your codebase and checks that they fire, see [TracerKit](https://tracerkit.com). [Magister](https://magistermarketing.com/) is a marketing agent platform that gives AI agents marketing context and tools.

## Other Go primitives

Other small open-source tools in the same set of Go primitives:

- [go-seo-crawler](https://github.com/coreyhaines31/go-seo-crawler): crawls a site and reports SEO problems
- [go-forms](https://github.com/coreyhaines31/go-forms): a single-binary endpoint that stores HTML form submissions
- [go-links](https://github.com/coreyhaines31/go-links): a short-link and UTM redirector with click reports
- [go-email-verifier](https://github.com/coreyhaines31/go-email-verifier): checks whether an email address can receive mail
- [go-sitemap](https://github.com/coreyhaines31/go-sitemap): checks sitemaps and robots.txt, and generates sitemaps
- [go-structured-data](https://github.com/coreyhaines31/go-structured-data): checks a page's JSON-LD structured data
- [go-og-image](https://github.com/coreyhaines31/go-og-image): writes 1200x630 Open Graph PNG images
- [go-link-preview](https://github.com/coreyhaines31/go-link-preview): reads a page's title, description, and Open Graph and Twitter tags
- [go-uptime](https://github.com/coreyhaines31/go-uptime): checks a site's status, response time, and TLS certificate expiry
- [go-webhooks](https://github.com/coreyhaines31/go-webhooks): stores incoming webhooks and forwards them with retries
- [go-invoice](https://github.com/coreyhaines31/go-invoice): renders an invoice PDF from JSON
- [go-email-auth](https://github.com/coreyhaines31/go-email-auth): checks a domain's SPF, DMARC, and DKIM records
- [go-llms-txt](https://github.com/coreyhaines31/go-llms-txt): checks that a site's llms.txt exists and has the usual shape

## License

[MIT](LICENSE)
