package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/report"
)

type capture struct {
	mu     sync.Mutex
	bodies [][]byte
	ct     []string
}

func (c *capture) handler(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.bodies = append(c.bodies, b)
		c.ct = append(c.ct, r.Method+" "+r.Header.Get("Content-Type"))
		c.mu.Unlock()
		w.WriteHeader(status)
	}
}

func f64(v float64) *float64 { return &v }

func sample(v report.Verdict) *report.Report {
	return &report.Report{
		Drill: "orders-db", RunID: "abc123", Verdict: v,
		Reasons:    []string{"check rows-match fail: bad count"},
		Measured:   report.Measured{RTOSeconds: f64(712.6), BackupAgeSeconds: f64(5400.2)},
		StartedAt:  time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC),
		FinishedAt: time.Date(2026, 12, 10, 1, 12, 0, 0, time.UTC),
	}
}

func TestEnabled(t *testing.T) {
	if (Config{}).Enabled() || !(Config{Slack: "x"}).Enabled() || !(Config{Webhook: "x"}).Enabled() {
		t.Fatal("Enabled wrong")
	}
}

func TestSendWebhookPayload(t *testing.T) {
	c := &capture{}
	srv := httptest.NewServer(c.handler(200))
	defer srv.Close()
	errs := Send(context.Background(), srv.Client(), Config{Webhook: srv.URL + "/hook", On: "fail"}, sample(report.Fail), "/runs/b1")
	if len(errs) != 0 || len(c.bodies) != 1 {
		t.Fatalf("errs %v bodies %d", errs, len(c.bodies))
	}
	if c.ct[0] != "POST application/json" {
		t.Errorf("request %q", c.ct[0])
	}
	var got map[string]any
	if err := json.Unmarshal(c.bodies[0], &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"drill": "orders-db", "runID": "abc123", "verdict": "FAIL",
		"reasons": []any{"check rows-match fail: bad count"}, "rtoSeconds": 712.6, "backupAgeSeconds": 5400.2,
		"startedAt": "2026-12-10T01:00:00Z", "finishedAt": "2026-12-10T01:12:00Z", "bundle": "/runs/b1",
	}
	if len(got) != len(want) {
		t.Errorf("fields %v", got)
	}
	for k, v := range want {
		if a, b := toJSON(got[k]), toJSON(v); a != b {
			t.Errorf("%s = %s, want %s", k, a, b)
		}
	}
}

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestSendWebhookNullWhenNotMeasured(t *testing.T) {
	c := &capture{}
	srv := httptest.NewServer(c.handler(200))
	defer srv.Close()
	r := sample(report.Error)
	r.Measured = report.Measured{}
	r.Reasons = nil
	Send(context.Background(), srv.Client(), Config{Webhook: srv.URL, On: "fail"}, r, "b")
	s := string(c.bodies[0])
	if !strings.Contains(s, `"rtoSeconds":null`) || !strings.Contains(s, `"backupAgeSeconds":null`) || !strings.Contains(s, `"reasons":[]`) {
		t.Errorf("body %s", s)
	}
}

func TestSendSlackText(t *testing.T) {
	c := &capture{}
	srv := httptest.NewServer(c.handler(200))
	defer srv.Close()
	r := sample(report.Fail)
	r.Reasons = []string{"first", "second"}
	if errs := Send(context.Background(), srv.Client(), Config{Slack: srv.URL, On: "fail"}, r, "b"); len(errs) != 0 {
		t.Fatal(errs)
	}
	var got struct{ Text string }
	if err := json.Unmarshal(c.bodies[0], &got); err != nil {
		t.Fatal(err)
	}
	want := "restorewitness: orders-db FAIL (rto 11m53s, backup age 1h30m0s)\n• first\n• second"
	if got.Text != want {
		t.Errorf("text %q, want %q", got.Text, want)
	}
	r.Measured = report.Measured{}
	r.Reasons = nil
	c.bodies = nil
	Send(context.Background(), srv.Client(), Config{Slack: srv.URL, On: "fail"}, r, "b")
	json.Unmarshal(c.bodies[0], &got)
	if got.Text != "restorewitness: orders-db FAIL (rto n/a, backup age n/a)" {
		t.Errorf("text %q", got.Text)
	}
}

func TestSendSkipsOnPass(t *testing.T) {
	c := &capture{}
	srv := httptest.NewServer(c.handler(200))
	defer srv.Close()
	for _, on := range []string{"fail", ""} {
		Send(context.Background(), srv.Client(), Config{Webhook: srv.URL, Slack: srv.URL, On: on}, sample(report.Pass), "b")
	}
	if len(c.bodies) != 0 {
		t.Fatalf("sent %d on PASS", len(c.bodies))
	}
	for _, v := range []report.Verdict{report.Fail, report.Error} {
		Send(context.Background(), srv.Client(), Config{Webhook: srv.URL, On: "fail"}, sample(v), "b")
	}
	if len(c.bodies) != 2 {
		t.Fatalf("FAIL and ERROR must notify, sent %d", len(c.bodies))
	}
}

func TestSendAlways(t *testing.T) {
	c := &capture{}
	srv := httptest.NewServer(c.handler(200))
	defer srv.Close()
	Send(context.Background(), srv.Client(), Config{Webhook: srv.URL, Slack: srv.URL, On: "always"}, sample(report.Pass), "b")
	if len(c.bodies) != 2 {
		t.Fatalf("sent %d, want 2", len(c.bodies))
	}
}

func TestSendTargetsIndependent(t *testing.T) {
	c := &capture{}
	srv := httptest.NewServer(c.handler(200))
	defer srv.Close()
	errs := Send(context.Background(), srv.Client(), Config{Webhook: "http://127.0.0.1:1/x", Slack: srv.URL, On: "fail"}, sample(report.Fail), "b")
	if len(errs) != 1 || len(c.bodies) != 1 {
		t.Fatalf("errs %v bodies %d", errs, len(c.bodies))
	}
}

func TestSendErrorHidesURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	secret := "/services/T000/B000/SECRETTOKEN"
	errs := Send(context.Background(), srv.Client(), Config{Slack: srv.URL + secret, On: "fail"}, sample(report.Fail), "b")
	if len(errs) != 1 || errs[0].Error() != "notify slack ("+host+"): status 500" {
		t.Fatalf("errs %v", errs)
	}

	cases := map[string]Config{
		"refused": {Webhook: "http://127.0.0.1:1" + secret, On: "fail"},
		"badurl":  {Webhook: "http://bad host" + secret + "\x7f", On: "fail"},
		"scheme":  {Slack: "ftp://example.com" + secret, On: "fail"},
		"nohost":  {Slack: "token" + secret, On: "fail"},
	}
	for name, cfg := range cases {
		errs := Send(context.Background(), &http.Client{Timeout: time.Second}, cfg, sample(report.Fail), "b")
		if len(errs) != 1 {
			t.Fatalf("%s: errs %v", name, errs)
		}
		if strings.Contains(errs[0].Error(), "SECRETTOKEN") || strings.Contains(errs[0].Error(), "/services") {
			t.Errorf("%s leaks URL: %v", name, errs[0])
		}
	}
}

func TestSendSlowWebhookDoesNotStarveSlack(t *testing.T) {
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	defer close(release)
	c := &capture{}
	srv := httptest.NewServer(c.handler(200))
	defer srv.Close()
	cfg := Config{Webhook: slow.URL, Slack: srv.URL, On: "fail", Timeout: 50 * time.Millisecond}
	errs := Send(context.Background(), &http.Client{}, cfg, sample(report.Fail), "b")
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "notify webhook") {
		t.Fatalf("errs %v", errs)
	}
	if len(c.bodies) != 1 {
		t.Fatalf("slack got %d posts, want 1", len(c.bodies))
	}
}

func TestSendDoesNotFollowRedirect(t *testing.T) {
	c := &capture{}
	target := httptest.NewServer(c.handler(200))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, cl := range []*http.Client{nil, srv.Client()} {
		errs := Send(context.Background(), cl, Config{Webhook: srv.URL, On: "fail"}, sample(report.Fail), "b")
		if len(errs) != 1 || errs[0].Error() != "notify webhook ("+host+"): status 307" {
			t.Fatalf("errs %v", errs)
		}
	}
	if len(c.bodies) != 0 {
		t.Fatalf("redirect followed %d times", len(c.bodies))
	}
}
