package audit

import (
	"crypto/ed25519"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/evidence"
	"github.com/SaiPisey2/restorewitness/internal/report"
)

var base = time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)

func f64(v float64) *float64 { return &v }

type spec struct {
	drill     string
	verdict   report.Verdict
	at        time.Time
	rto       *float64
	age       *float64
	ephemeral bool
}

func writeRun(t *testing.T, dir string, priv ed25519.PrivateKey, s spec) string {
	t.Helper()
	r := &report.Report{
		Drill: s.drill, RunID: "r" + s.at.Format("0102150405"), Verdict: s.verdict, StartedAt: s.at, FinishedAt: s.at.Add(time.Minute),
		Measured: report.Measured{RTOSeconds: s.rto, BackupAgeSeconds: s.age}, Objectives: report.Objectives{RTOSeconds: 600, RPOSeconds: 86400},
		EphemeralKey: s.ephemeral,
	}
	p, err := report.WriteBundle(dir, r, priv, s.at)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func key(t *testing.T) (ed25519.PrivateKey, string) {
	t.Helper()
	priv, err := evidence.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return priv, evidence.Fingerprint(priv.Public().(ed25519.PublicKey))
}

func drillOf(t *testing.T, s *Summary, name string) DrillSummary {
	t.Helper()
	for _, d := range s.Drills {
		if d.Drill == name {
			return d
		}
	}
	t.Fatalf("drill %q not in summary", name)
	return DrillSummary{}
}

func TestCollectCounts(t *testing.T) {
	dir := t.TempDir()
	priv, fp := key(t)
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base, rto: f64(100)})
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Fail, at: base.Add(time.Hour)})
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Error, at: base.Add(2 * time.Hour)})
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base.Add(3 * time.Hour), rto: f64(200)})
	writeRun(t, dir, priv, spec{drill: "api", verdict: report.Pass, at: base, rto: f64(50)})
	s, err := Collect(dir, 0, fp, nil, base.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !s.Pinned || s.Fingerprint != fp || len(s.Drills) != 2 || s.Drills[0].Drill != "api" {
		t.Fatalf("summary %+v", s)
	}
	d := drillOf(t, s, "db")
	if d.Runs != 4 || d.Pass != 2 || d.Fail != 1 || d.Error != 1 || d.PassRate != 0.5 {
		t.Fatalf("db %+v", d)
	}
	if d.Last.Verdict != "PASS" || !d.Last.StartedAt.Equal(base.Add(3*time.Hour)) || d.Last.Status != Verified {
		t.Fatalf("last %+v", d.Last)
	}
	if d.RunsDetail[0].StartedAt.Before(d.RunsDetail[3].StartedAt) {
		t.Fatal("runs not newest first")
	}
	if d.RTOObjectiveSeconds != 600 {
		t.Fatalf("objective %v", d.RTOObjectiveSeconds)
	}
}

func TestAuditInvalidNotCounted(t *testing.T) {
	dir := t.TempDir()
	priv, fp := key(t)
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Fail, at: base})
	bad := writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base.Add(time.Hour), rto: f64(10)})
	if err := os.WriteFile(filepath.Join(bad, "report.md"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	other, _ := key(t)
	foreign := writeRun(t, dir, other, spec{drill: "db", verdict: report.Pass, at: base.Add(2 * time.Hour)})
	s, err := Collect(dir, 0, fp, nil, base.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	d := drillOf(t, s, "db")
	if d.Runs != 1 || d.Pass != 0 || d.PassRate != 0 || d.RTOMin != nil {
		t.Fatalf("invalid bundles leaked into stats: %+v", d)
	}
	if s.InvalidTotal != 2 || len(s.Invalid) != 2 {
		t.Fatalf("invalid %+v", s.Invalid)
	}
	ids := map[string][]string{}
	for _, iv := range s.Invalid {
		ids[iv.ID] = iv.Problems
	}
	if len(ids[filepath.Base(bad)]) == 0 || len(ids[filepath.Base(foreign)]) == 0 {
		t.Fatalf("invalid ids %v", ids)
	}
}

func TestAuditUnpinnedAndEphemeral(t *testing.T) {
	dir := t.TempDir()
	priv, _ := key(t)
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base, ephemeral: true})
	s, err := Collect(dir, 0, "", nil, base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	r := drillOf(t, s, "db").RunsDetail[0]
	if s.Pinned || r.Status != Unpinned || !r.Ephemeral {
		t.Fatalf("%+v %+v", s, r)
	}
}

func TestAuditUnreadableReportIsInvalid(t *testing.T) {
	dir := t.TempDir()
	priv, _ := key(t)
	p := writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base})
	if err := os.Remove(filepath.Join(p, "report.json")); err != nil {
		t.Fatal(err)
	}
	s, err := Collect(dir, 0, "", nil, base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if s.InvalidTotal != 1 || len(s.Drills) != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestCollectSince(t *testing.T) {
	dir := t.TempDir()
	priv, fp := key(t)
	now := base.Add(100 * time.Hour)
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base})
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: now.Add(-2 * time.Hour)})
	old := writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base.Add(time.Hour)})
	os.WriteFile(filepath.Join(old, "report.md"), []byte("x"), 0o644)
	s, err := Collect(dir, 24*time.Hour, fp, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if d := drillOf(t, s, "db"); d.Runs != 1 {
		t.Fatalf("runs %d", d.Runs)
	}
	if s.Since == nil || !s.Since.Equal(now.Add(-24*time.Hour)) {
		t.Fatalf("since %v", s.Since)
	}
	if s.InvalidTotal != 1 {
		t.Fatalf("old invalid bundle must still be shown, got %d", s.InvalidTotal)
	}
}

func TestRTOStatsAndGap(t *testing.T) {
	dir := t.TempDir()
	priv, _ := key(t)
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base, rto: f64(100), age: f64(30)})
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Fail, at: base.Add(time.Hour), rto: f64(999), age: f64(90)})
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base.Add(2 * time.Hour), rto: f64(300)})
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base.Add(10 * time.Hour), rto: f64(200)})
	writeRun(t, dir, priv, spec{drill: "one", verdict: report.Pass, at: base})
	s, err := Collect(dir, 0, "", nil, base.Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	d := drillOf(t, s, "db")
	if *d.RTOMin != 100 || *d.RTOMedian != 200 || *d.RTOMax != 300 {
		t.Fatalf("rto %v %v %v", *d.RTOMin, *d.RTOMedian, *d.RTOMax)
	}
	if *d.MaxBackupAgeSeconds != 90 {
		t.Fatalf("age %v", *d.MaxBackupAgeSeconds)
	}
	if d.LongestGapSeconds == nil || *d.LongestGapSeconds != 8*3600 {
		t.Fatalf("gap %v", d.LongestGapSeconds)
	}
	if o := drillOf(t, s, "one"); o.LongestGapSeconds != nil || o.RTOMin != nil {
		t.Fatalf("one %+v", o)
	}
}

func TestCollectSkipsSymlinksAndStrangeNames(t *testing.T) {
	dir := t.TempDir()
	priv, _ := key(t)
	p := writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base})
	outside := writeRun(t, t.TempDir(), priv, spec{drill: "evil", verdict: report.Pass, at: base})
	if err := os.Symlink(outside, filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	os.Mkdir(filepath.Join(dir, "has space"), 0o755)
	os.WriteFile(filepath.Join(dir, "file.txt"), []byte("x"), 0o644)
	_ = p
	s, err := Collect(dir, 0, "", nil, base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Drills) != 1 || s.InvalidTotal != 0 {
		t.Fatalf("%+v", s)
	}
}

func sample(t *testing.T) *Summary {
	t.Helper()
	dir := t.TempDir()
	priv, fp := key(t)
	writeRun(t, dir, priv, spec{drill: "db2", verdict: report.Pass, at: base, rto: f64(90), age: f64(3600)})
	writeRun(t, dir, priv, spec{drill: "db", verdict: report.Fail, at: base.Add(time.Hour), ephemeral: true})
	bad := writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base.Add(2 * time.Hour)})
	os.WriteFile(filepath.Join(bad, "report.md"), []byte("x"), 0o644)
	s, err := Collect(dir, 0, fp, nil, base.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRenderHTMLSelfContained(t *testing.T) {
	s := sample(t)
	// a forged report.json can carry any drill name
	s.Drills[0].Drill = "<b>db</b>&"
	s.Drills[0].RunsDetail[0].Drill = "<b>db</b>&"
	s.Invalid[0].ID = "<script>x</script>"
	out, err := RenderHTML(s)
	if err != nil {
		t.Fatal(err)
	}
	h := string(out)
	for _, bad := range []string{"<script", "http://", "https://", "<b>db</b>", "<link", "src="} {
		if strings.Contains(h, bad) {
			t.Fatalf("html contains %q", bad)
		}
	}
	for _, want := range []string{"&lt;b&gt;db&lt;/b&gt;", "<style>", "Invalid evidence", "How to check this report", "restorewitness verify", "ephemeral", "prefers-color-scheme"} {
		if !strings.Contains(h, want) {
			t.Fatalf("html missing %q", want)
		}
	}
}

func TestRenderMarkdown(t *testing.T) {
	s := sample(t)
	md := string(RenderMarkdown(s))
	for _, want := range []string{"# restorewitness evidence report", "## Summary", "## Invalid evidence", "ephemeral", "0/1 (0.0%)", "restorewitness verify"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown missing %q\n%s", want, md)
		}
	}
	if strings.Contains(md, "<b>db</b>&|") {
		t.Fatal("unescaped")
	}
}

func TestRenderJSON(t *testing.T) {
	b, err := RenderJSON(sample(t))
	if err != nil || !strings.Contains(string(b), `"invalidTotal": 1`) {
		t.Fatalf("%v %s", err, b)
	}
}

func copyBundle(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.Mkdir(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	files, _ := os.ReadDir(src)
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(src, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, f.Name()), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRateFloorsAndClamps(t *testing.T) {
	for _, c := range []struct {
		pass, runs int
		want       string
	}{{299, 300, "299/300 (99.6%)"}, {999, 1000, "999/1000 (99.9%)"}, {19999, 20000, "19999/20000 (99.9%)"}, {1, 300, "1/300 (0.3%)"}, {1, 2000, "1/2000 (0.1%)"}, {1999, 2000, "1999/2000 (99.9%)"}, {300, 300, "300/300 (100.0%)"}, {0, 5, "0/5 (0.0%)"}, {2, 3, "2/3 (66.6%)"}} {
		if got := rate(DrillSummary{Pass: c.pass, Runs: c.runs}); got != c.want {
			t.Errorf("%d/%d: got %q want %q", c.pass, c.runs, got, c.want)
		}
	}
	md := string(RenderMarkdown(&Summary{Drills: []DrillSummary{{Drill: "d", Runs: 300, Pass: 299, Last: Run{Verdict: "PASS"}}}}))
	if !strings.Contains(md, "299/300 (99.6%)") || strings.Contains(md, "100") {
		t.Fatalf("markdown:\n%s", md)
	}
}

func TestCollectRejectsMismatchedAndDuplicateBundles(t *testing.T) {
	dir := t.TempDir()
	priv, fp := key(t)
	p := writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base})
	copyBundle(t, p, filepath.Join(dir, "db-20261201T030001Z-"+"r"+base.Format("0102150405")))
	copyBundle(t, p, filepath.Join(dir, "other-20261201T030000Z-x"))
	s, err := Collect(dir, 0, fp, nil, base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if d := drillOf(t, s, "db"); d.Runs != 1 || d.RunsDetail[0].ID != filepath.Base(p) {
		t.Fatalf("db %+v", d)
	}
	got := map[string]string{}
	for _, iv := range s.Invalid {
		got[iv.ID] = strings.Join(iv.Problems, ";")
	}
	if s.InvalidTotal != 2 || got["other-20261201T030000Z-x"] != "directory name does not match the signed report (drill/run id)" ||
		got["db-20261201T030001Z-r"+base.Format("0102150405")] != "duplicate of "+filepath.Base(p) {
		t.Fatalf("invalid %v", got)
	}
}

func TestSkippedZeroTimeAndVerdict(t *testing.T) {
	dir := t.TempDir()
	priv, _ := key(t)
	writeRun(t, dir, priv, spec{drill: "db", verdict: "WEIRD", at: time.Time{}})
	outside := t.TempDir()
	os.Symlink(outside, filepath.Join(dir, "link"))
	os.Mkdir(filepath.Join(dir, "has space"), 0o755)
	s, err := Collect(dir, time.Hour, "", nil, base)
	if err != nil {
		t.Fatal(err)
	}
	d := drillOf(t, s, "db")
	if d.Runs != 1 || d.Error != 1 || d.Last.Verdict != "ERROR" {
		t.Fatalf("%+v", d)
	}
	if len(s.Skipped) != 2 || s.Skipped[0] != "has space" || s.Skipped[1] != "link" {
		t.Fatalf("skipped %v", s.Skipped)
	}
	md := string(RenderMarkdown(s))
	h, _ := RenderHTML(s)
	if !strings.Contains(md, "unknown") || !strings.Contains(md, "Skipped entries") || !strings.Contains(string(h), "Skipped entries") {
		t.Fatalf("render:\n%s", md)
	}
}

func TestEvenCountMedianAndSubTenSeconds(t *testing.T) {
	dir := t.TempDir()
	priv, _ := key(t)
	for i, v := range []float64{10, 20, 30, 0.4} {
		writeRun(t, dir, priv, spec{drill: "db", verdict: report.Pass, at: base.Add(time.Duration(i) * time.Hour), rto: f64(v)})
	}
	s, err := Collect(dir, 0, "", nil, base.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	d := drillOf(t, s, "db")
	if *d.RTOMedian != 15 || *d.RTOMin != 0.4 {
		t.Fatalf("median %v min %v", *d.RTOMedian, *d.RTOMin)
	}
	if secs(d.RTOMin) != "0.4s" {
		t.Fatalf("secs %q", secs(d.RTOMin))
	}
}
