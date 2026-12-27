// Command analytics runs the self-hosted pageview collector.
//
// Settings come from the environment:
//
//	ANALYTICS_PORT          port to listen on (default 8787)
//	ANALYTICS_BIND          127.0.0.1 (default) or 0.0.0.0 for every interface
//	ANALYTICS_DATA          event file path (default analytics-events.tsv)
//	ANALYTICS_REPORT_TOKEN  when set, the reports require this token
//
// It exits 0 after a clean shutdown on SIGINT or SIGTERM, 2 when a setting is invalid, and 1
// when it cannot listen or serve.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/coreyhaines31/go-analytics"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.LookupEnv, os.Stderr)
	stop()
	os.Exit(code)
}

type settings struct {
	bind  string
	port  uint64
	cfg   analytics.Config
	token bool
}

// loadSettings reads the ANALYTICS_* variables through lookup.
func loadSettings(lookup func(string) (string, bool)) (settings, error) {
	get := func(key, def string) string {
		if v, ok := lookup(key); ok {
			return v
		}
		return def
	}
	port, err := strconv.ParseUint(get("ANALYTICS_PORT", "8787"), 10, 64)
	if err != nil || port == 0 || port > 65_535 {
		return settings{}, errors.New("ANALYTICS_PORT must be a port number from 1 to 65535")
	}
	bind := get("ANALYTICS_BIND", "127.0.0.1")
	if bind != "127.0.0.1" && bind != "0.0.0.0" {
		return settings{}, errors.New("ANALYTICS_BIND must be 127.0.0.1 or 0.0.0.0")
	}
	data := get("ANALYTICS_DATA", "analytics-events.tsv")
	if data == "" {
		return settings{}, errors.New("ANALYTICS_DATA must not be empty")
	}
	token := get("ANALYTICS_REPORT_TOKEN", "")
	return settings{
		bind:  bind,
		port:  port,
		cfg:   analytics.Config{DataPath: data, ReportToken: token},
		token: token != "",
	}, nil
}

// run serves until ctx is done and returns the process exit code.
func run(ctx context.Context, lookup func(string) (string, bool), stderr io.Writer) int {
	s, err := loadSettings(lookup)
	if err != nil {
		fmt.Fprintf(stderr, "analytics: %v\n", err)
		return 2
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(s.bind, strconv.FormatUint(s.port, 10)))
	if err != nil {
		fmt.Fprintf(stderr, "analytics: %v\n", err)
		return 1
	}
	guarded := ""
	if s.token {
		guarded = " (token required)"
	}
	fmt.Fprintf(stderr, "analytics: listening on http://%s:%d, storing events in %s\n", s.bind, s.port, s.cfg.DataPath)
	fmt.Fprintf(stderr, "analytics: snippet at /a.js, report at /report%s\n", guarded)

	srv := &http.Server{
		Handler:           analytics.NewHandler(s.cfg),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		fmt.Fprintf(stderr, "analytics: %v\n", err)
		return 1
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		fmt.Fprintf(stderr, "analytics: %v\n", err)
		return 1
	}
	return 0
}
