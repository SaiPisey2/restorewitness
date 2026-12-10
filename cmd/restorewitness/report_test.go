package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/evidence"
	"github.com/SaiPisey2/restorewitness/internal/report"
)

func reportFixture(t *testing.T) (runs, fp, pubFile string, bundles []string) {
	t.Helper()
	d := t.TempDir()
	priv, err := evidence.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	prefix := filepath.Join(d, "rw")
	if err := evidence.WriteKeyPair(prefix, priv); err != nil {
		t.Fatal(err)
	}
	runs = filepath.Join(d, "runs")
	at := time.Now().UTC().Add(-time.Hour)
	for _, name := range []string{"alpha", "beta"} {
		p, err := report.WriteBundle(runs, &report.Report{Drill: name, RunID: "r1", Verdict: report.Pass, StartedAt: at, FinishedAt: at}, priv, at)
		if err != nil {
			t.Fatal(err)
		}
		bundles = append(bundles, p)
	}
	pub, _ := evidence.LoadPublicKey(prefix + ".pub")
	return runs, evidence.Fingerprint(pub), prefix + ".pub", bundles
}

func TestReportExitCodes(t *testing.T) {
	runs, fp, pubFile, bundles := reportFixture(t)
	if out, _, err := runCLI("report", "--runs", runs, "--expect", fp); err != nil || !strings.Contains(out, "alpha") || !strings.Contains(out, "beta") {
		t.Fatalf("clean pinned: %v %q", err, out)
	}
	if err := os.WriteFile(filepath.Join(bundles[0], "report.md"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, err := runCLI("report", "--runs", runs, "--expect", fp)
	if exitCode(err) != 1 || !strings.Contains(out, "Invalid evidence") || !strings.Contains(out, filepath.Base(bundles[0])) {
		t.Fatalf("pinned tampered: %v %q", err, out)
	}
	if _, _, err := runCLI("report", "--runs", runs, "--pub", pubFile); exitCode(err) != 1 {
		t.Fatalf("pub pinned tampered: %v", err)
	}
	if out, _, err := runCLI("report", "--runs", runs, "--format", "md"); err != nil || !strings.Contains(out, "unpinned") {
		t.Fatalf("unpinned tampered: %v %q", err, out)
	}
	for _, args := range [][]string{
		{"report"},
		{"report", "--runs", runs, "--expect", ""},
		{"report", "--runs", runs, "--pub", ""},
		{"report", "--runs", runs, "--expect", "SHA256:other", "--pub", pubFile},
		{"report", "--runs", runs, "--format", "pdf"},
		{"report", "--runs", runs, "--since", "-1h"},
		{"report", "--runs", filepath.Join(runs, "missing")},
		{"report", "--runs", runs, "-o", ""},
	} {
		if _, _, err := runCLI(args...); exitCode(err) != 3 {
			t.Fatalf("%v: want exit 3, got %v", args, err)
		}
	}
}

func TestReportFormatFlag(t *testing.T) {
	runs, _, _, _ := reportFixture(t)
	for format, want := range map[string]string{"html": "<!DOCTYPE html>", "md": "# restorewitness evidence report", "json": `"drills"`} {
		out, _, err := runCLI("report", "--runs", runs, "--format", format)
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("%s: %v %q", format, err, out)
		}
	}
	file := filepath.Join(t.TempDir(), "r.html")
	for i := 0; i < 2; i++ { // second run overwrites
		out, _, err := runCLI("report", "--runs", runs, "-o", file)
		if err != nil || out != "" {
			t.Fatalf("-o: %v %q", err, out)
		}
	}
	b, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(b), "<!DOCTYPE html>") {
		t.Fatalf("file: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(file), ".report-*")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}
