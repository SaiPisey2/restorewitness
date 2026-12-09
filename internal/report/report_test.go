package report

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"encoding/xml"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/evidence"
	"github.com/SaiPisey2/restorewitness/internal/metrics"
)

func f64(v float64) *float64 { return &v }

func sample() *Report {
	code := 0
	return &Report{
		Drill: "pg", RunID: "abc123", ToolVersion: "v0.1.0",
		Checks: []CheckResult{
			{Name: "rows", Type: "exec", Status: "pass", ExitCode: &code, Attempts: 1, DurationSeconds: 1.5},
			{Name: "http", Type: "http", Status: "fail", Message: "status 500", Attempts: 3},
			{Name: "skip", Type: "exec", Status: "skipped"},
		},
		Objectives: Objectives{RTOSeconds: 600, RPOSeconds: 3600},
		Measured:   Measured{RTOSeconds: f64(700), BackupAgeSeconds: f64(100)},
		Verdict:    Fail, Reasons: []string{"rto exceeded"},
		Compliance: []string{"SOC2-A1.2"},
		StartedAt:  time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		FinishedAt: time.Date(2026, 1, 2, 3, 20, 0, 0, time.UTC),
	}
}

func TestReportJSONShape(t *testing.T) {
	b, err := json.Marshal(&Report{Drill: "d"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"checks", "reasons", "warnings", "compliance"} {
		if a, ok := m[k].([]any); !ok || len(a) != 0 {
			t.Errorf("%s = %v, want []", k, m[k])
		}
	}
	if s, ok := m["sandboxNamespaces"].(map[string]any); !ok || len(s) != 0 {
		t.Errorf("sandboxNamespaces = %v, want {}", m["sandboxNamespaces"])
	}
	meas := m["measured"].(map[string]any)
	if v, ok := meas["rtoSeconds"]; !ok || v != nil {
		t.Errorf("measured.rtoSeconds = %v, want null", v)
	}
	for _, k := range []string{"runID", "toolVersion", "startedAt", "finishedAt", "ephemeralKey", "objectives"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing key %s", k)
		}
	}
	if _, ok := m["Fingerprint"]; ok {
		t.Error("fingerprint leaked into JSON")
	}
}

type suite struct {
	Name     string `xml:"name,attr"`
	Tests    int    `xml:"tests,attr"`
	Failures int    `xml:"failures,attr"`
	Errors   int    `xml:"errors,attr"`
	Skipped  int    `xml:"skipped,attr"`
	Cases    []struct {
		Name    string    `xml:"name,attr"`
		Failure *struct{} `xml:"failure"`
		Error   *struct{} `xml:"error"`
		Skipped *struct{} `xml:"skipped"`
	} `xml:"testcase"`
}

func parse(t *testing.T, b []byte) suite {
	t.Helper()
	var s suite
	if err := xml.Unmarshal(b, &s); err != nil {
		t.Fatalf("bad xml: %v\n%s", err, b)
	}
	return s
}

func TestRenderJUnitCounts(t *testing.T) {
	b, err := RenderJUnit(sample())
	if err != nil {
		t.Fatal(err)
	}
	s := parse(t, b)
	if s.Name != "restorewitness/pg" || s.Tests != 5 || s.Failures != 2 || s.Errors != 0 || s.Skipped != 1 {
		t.Errorf("suite = %+v", s)
	}
	last := s.Cases[len(s.Cases)-2:]
	if last[0].Name != "rto" || last[0].Failure == nil {
		t.Errorf("rto case = %+v", last[0])
	}
	if last[1].Name != "rpo" || last[1].Failure != nil {
		t.Errorf("rpo case = %+v", last[1])
	}
}

func TestRenderJUnitError(t *testing.T) {
	r := &Report{Drill: "pg", Verdict: Error, Checks: []CheckResult{{Name: "c", Status: "error", Message: "boom"}}}
	b, err := RenderJUnit(r)
	if err != nil {
		t.Fatal(err)
	}
	s := parse(t, b)
	if s.Tests != 3 || s.Errors != 3 || s.Failures != 0 {
		t.Errorf("suite = %+v", s)
	}
}

func TestRenderMarkdown(t *testing.T) {
	r := sample()
	r.Fingerprint = "SHA256:abc"
	md := string(RenderMarkdown(r))
	for _, want := range []string{"FAIL", "rto exceeded", "SOC2-A1.2", "| http | http | fail |",
		"restorewitness verify <dir> --expect <fingerprint published by the drill operator>",
		"Signed by (self-reported): SHA256:abc\n",
		"Do not pin from this file; get the fingerprint from the operator out of band.",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "--expect SHA256:abc") {
		t.Errorf("markdown suggests pinning the self-reported key:\n%s", md)
	}
}

func TestRenderMarkdownFlattensListItems(t *testing.T) {
	r := sample()
	r.Warnings = []string{"line one\nline two\r\n- injected"}
	md := string(RenderMarkdown(r))
	if !strings.Contains(md, "- line one line two  - injected\n") {
		t.Errorf("list item not flattened:\n%s", md)
	}
	if strings.Contains(md, "\n- injected") {
		t.Errorf("newline in item created a new list entry:\n%s", md)
	}
}

func TestWriteBundleVerifies(t *testing.T) {
	priv, err := evidence.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	dir, err := WriteBundle(out, sample(), priv, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(out, "pg-20260102T030405Z-abc123"); dir != want {
		t.Errorf("dir = %s, want %s", dir, want)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 6 {
		t.Errorf("got %d files, want 6", len(ents))
	}
	if _, err := evidence.Verify(dir, evidence.Fingerprint(priv.Public().(ed25519.PublicKey)), nil); err != nil {
		t.Fatalf("verify: %v", err)
	}
	md, _ := os.ReadFile(filepath.Join(dir, "report.md"))
	if !strings.Contains(string(md), evidence.Fingerprint(priv.Public().(ed25519.PublicKey))) {
		t.Error("report.md lacks real fingerprint")
	}
	var back Report
	js, _ := os.ReadFile(filepath.Join(dir, "report.json"))
	if err := json.Unmarshal(js, &back); err != nil || back.Schema != Schema {
		t.Errorf("report.json schema = %q err=%v", back.Schema, err)
	}
	if _, err := WriteBundle(out, sample(), priv, now); err == nil {
		t.Error("second write to same dir should fail")
	}
}

func TestMetricsInputMatchesBundle(t *testing.T) {
	priv, err := evidence.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	r := sample()
	in := MetricsInput(r)
	if in.Drill != "pg" || in.Verdict != "FAIL" || in.ChecksFailed != 1 || !in.Finished.Equal(r.FinishedAt) ||
		in.RTOSeconds != r.Measured.RTOSeconds || in.BackupAgeSeconds != r.Measured.BackupAgeSeconds {
		t.Fatalf("input %+v", in)
	}
	dir, err := WriteBundle(t.TempDir(), r, priv, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	prom, _ := os.ReadFile(filepath.Join(dir, "metrics.prom"))
	if !bytes.Equal(prom, metrics.Render(in)) {
		t.Fatal("metrics.prom differs from metrics.Render(MetricsInput(r))")
	}
}

func TestWriteBundleRemovesDirOnError(t *testing.T) {
	priv, err := evidence.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	r := sample()
	nan := math.NaN()
	r.Measured.RTOSeconds = &nan // json cannot encode NaN, so the write fails after the dir exists
	if _, err := WriteBundle(out, r, priv, time.Now()); err == nil {
		t.Fatal("expected error")
	}
	ents, _ := os.ReadDir(out)
	if len(ents) != 0 {
		t.Errorf("partial bundle left behind: %v", ents)
	}
}
