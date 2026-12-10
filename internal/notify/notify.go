// Package notify sends drill results to a generic webhook and to Slack.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/report"
)

// Timeout bounds one notification request.
const Timeout = 10 * time.Second

// Config selects the targets and when to notify; On is "fail" (default) or "always".
type Config struct {
	Webhook, Slack, On string
	// Timeout bounds each target on its own; zero means Timeout.
	Timeout time.Duration
}

// Enabled reports whether any target is set.
func (c Config) Enabled() bool { return c.Webhook != "" || c.Slack != "" }

type payload struct {
	Drill            string    `json:"drill"`
	RunID            string    `json:"runID"`
	Verdict          string    `json:"verdict"`
	Reasons          []string  `json:"reasons"`
	RTOSeconds       *float64  `json:"rtoSeconds"`
	BackupAgeSeconds *float64  `json:"backupAgeSeconds"`
	StartedAt        time.Time `json:"startedAt"`
	FinishedAt       time.Time `json:"finishedAt"`
	Bundle           string    `json:"bundle"`
}

// Send posts the result to each configured target; errors name only the URL host, never the URL.
func Send(ctx context.Context, client *http.Client, c Config, r *report.Report, bundleDir string) []error {
	if c.On != "always" && r.Verdict == report.Pass {
		return nil
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = Timeout
	}
	cl := http.Client{}
	if client != nil {
		cl = *client
	}
	// a redirect could send the payload to a host the operator never named
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client = &cl
	var errs []error
	if c.Webhook != "" {
		p := payload{
			Drill: r.Drill, RunID: r.RunID, Verdict: string(r.Verdict), Reasons: r.Reasons,
			RTOSeconds: r.Measured.RTOSeconds, BackupAgeSeconds: r.Measured.BackupAgeSeconds,
			StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, Bundle: bundleDir,
		}
		if p.Reasons == nil {
			p.Reasons = []string{}
		}
		if err := post(ctx, client, timeout, "webhook", c.Webhook, p); err != nil {
			errs = append(errs, err)
		}
	}
	if c.Slack != "" {
		if err := post(ctx, client, timeout, "slack", c.Slack, map[string]string{"text": slackText(r)}); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

func dur(v *float64) string {
	if v == nil {
		return "n/a"
	}
	return time.Duration(*v * float64(time.Second)).Round(time.Second).String()
}

func slackText(r *report.Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "restorewitness: %s %s (rto %s, backup age %s)", r.Drill, r.Verdict, dur(r.Measured.RTOSeconds), dur(r.Measured.BackupAgeSeconds))
	for _, reason := range r.Reasons {
		b.WriteString("\n• " + reason)
	}
	return b.String()
}

func post(ctx context.Context, client *http.Client, timeout time.Duration, kind, rawURL string, body any) error {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("notify %s: invalid URL", kind)
	}
	label := fmt.Sprintf("notify %s (%s)", kind, u.Host)
	b, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("%s: invalid request", label)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // url.Error embeds the full URL
		}
		return fmt.Errorf("%s: %v", label, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s: status %d", label, resp.StatusCode)
	}
	return nil
}
