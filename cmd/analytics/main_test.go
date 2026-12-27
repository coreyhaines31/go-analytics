package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// When this variable is set, the test binary runs main instead of the tests, so the tests can
// start the real command as a child process.
const runMainEnv = "GO_ANALYTICS_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func env(vars map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := vars[k]
		return v, ok
	}
}

func TestSettingsHaveDefaults(t *testing.T) {
	s, err := loadSettings(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if s.bind != "127.0.0.1" || s.port != 8787 || s.cfg.DataPath != "analytics-events.tsv" || s.cfg.ReportToken != "" || s.token {
		t.Errorf("defaults %+v", s)
	}
	s, err = loadSettings(env(map[string]string{
		"ANALYTICS_PORT": "65535", "ANALYTICS_BIND": "0.0.0.0", "ANALYTICS_DATA": "/tmp/x.tsv", "ANALYTICS_REPORT_TOKEN": "t",
	}))
	if err != nil || s.port != 65535 || s.bind != "0.0.0.0" || s.cfg.DataPath != "/tmp/x.tsv" || s.cfg.ReportToken != "t" || !s.token {
		t.Errorf("settings %+v, %v", s, err)
	}
}

func TestBadSettingsExitWithCode2(t *testing.T) {
	cases := []struct {
		vars map[string]string
		msg  string
	}{
		{map[string]string{"ANALYTICS_PORT": "0"}, "ANALYTICS_PORT must be a port number from 1 to 65535"},
		{map[string]string{"ANALYTICS_PORT": "65536"}, "ANALYTICS_PORT must be a port number from 1 to 65535"},
		{map[string]string{"ANALYTICS_PORT": "http"}, "ANALYTICS_PORT must be a port number from 1 to 65535"},
		{map[string]string{"ANALYTICS_PORT": ""}, "ANALYTICS_PORT must be a port number from 1 to 65535"},
		{map[string]string{"ANALYTICS_PORT": "-1"}, "ANALYTICS_PORT must be a port number from 1 to 65535"},
		{map[string]string{"ANALYTICS_BIND": "localhost"}, "ANALYTICS_BIND must be 127.0.0.1 or 0.0.0.0"},
		{map[string]string{"ANALYTICS_BIND": ""}, "ANALYTICS_BIND must be 127.0.0.1 or 0.0.0.0"},
		{map[string]string{"ANALYTICS_DATA": ""}, "ANALYTICS_DATA must not be empty"},
	}
	for _, c := range cases {
		var stderr bytes.Buffer
		if code := run(context.Background(), env(c.vars), &stderr); code != 2 {
			t.Errorf("run(%v) = %d, want 2", c.vars, code)
		}
		if want := "analytics: " + c.msg + "\n"; stderr.String() != want {
			t.Errorf("run(%v) printed %q, want %q", c.vars, stderr.String(), want)
		}
	}
}

func TestAPortInUseExitsWithCode1(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	var stderr bytes.Buffer
	if code := run(context.Background(), env(map[string]string{"ANALYTICS_PORT": port}), &stderr); code != 1 {
		t.Errorf("run on a busy port = %d, want 1 (%s)", code, stderr.String())
	}
}

// freePort is a loopback port that was free a moment ago.
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

// TestCommandServesAndStopsOnSIGTERM starts the real command on a loopback port, records a
// pageview, reads the report, and stops the command with SIGTERM.
func TestCommandServesAndStopsOnSIGTERM(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGTERM is not available on Windows")
	}
	port := freePort(t)
	data := filepath.Join(t.TempDir(), "events.tsv")
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), runMainEnv+"=1", "ANALYTICS_PORT="+port, "ANALYTICS_DATA="+data, "ANALYTICS_REPORT_TOKEN=k")
	// With a pipe that is not a file, Wait returns only after all of stderr is copied.
	stderr, stderrW := io.Pipe()
	cmd.Stderr = stderrW
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()

	lines := bufio.NewScanner(stderr)
	var banner []string
	for len(banner) < 2 && lines.Scan() {
		banner = append(banner, lines.Text())
	}
	want := []string{
		"analytics: listening on http://127.0.0.1:" + port + ", storing events in " + data,
		"analytics: snippet at /a.js, report at /report (token required)",
	}
	if strings.Join(banner, "\n") != strings.Join(want, "\n") {
		t.Fatalf("banner %q, want %q", banner, want)
	}
	rest := make(chan string, 1)
	go func() {
		var more []string
		for lines.Scan() {
			more = append(more, lines.Text())
		}
		rest <- strings.Join(more, "\n")
	}()

	base := "http://127.0.0.1:" + port
	req, _ := http.NewRequest("POST", base+"/e", strings.NewReader(`{"p":"/launch?utm_campaign=v1"}`))
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; rv:121.0) Gecko/20100101 Firefox/121.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("POST /e = %d", resp.StatusCode)
	}
	resp, err = http.Get(base + "/api/report?token=k")
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		Pageviews    int `json:"pageviews"`
		TopCampaigns []struct {
			Campaign string `json:"campaign"`
		} `json:"top_campaigns"`
	}
	err = json.NewDecoder(resp.Body).Decode(&r)
	resp.Body.Close()
	if err != nil || r.Pageviews != 1 || len(r.TopCampaigns) != 1 || r.TopCampaigns[0].Campaign != "v1" {
		t.Errorf("report %+v, %v", r, err)
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { err := cmd.Wait(); stderrW.Close(); exited <- err }()
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("command exited with %v after SIGTERM, want exit code 0", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("command did not stop after SIGTERM")
	}
	if extra := <-rest; extra != "" {
		t.Errorf("unexpected output after the banner: %q", extra)
	}
}
