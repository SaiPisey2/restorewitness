package report

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/evidence"
	"github.com/SaiPisey2/restorewitness/internal/metrics"
)

// WriteBundle writes and signs the evidence bundle under outDir and returns its path.
func WriteBundle(outDir string, r *Report, priv ed25519.PrivateKey, now time.Time) (path string, err error) {
	rep := *r
	if rep.Schema == "" {
		rep.Schema = Schema
	}
	rep.Fingerprint = evidence.Fingerprint(priv.Public().(ed25519.PublicKey))

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", err
	}
	dir := filepath.Join(outDir, fmt.Sprintf("%s-%s-%s", rep.Drill, now.UTC().Format("20060102T150405Z"), rep.RunID))
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir) // an unsigned partial bundle must not look like evidence
		}
	}()

	js, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return "", err
	}
	junit, err := RenderJUnit(&rep)
	if err != nil {
		return "", err
	}
	prom := metrics.Render(MetricsInput(&rep))
	files := map[string][]byte{
		"report.json":  append(js, '\n'),
		"report.md":    RenderMarkdown(&rep),
		"junit.xml":    junit,
		"metrics.prom": prom,
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return "", err
		}
	}
	if err := evidence.Sign(dir, priv, now); err != nil {
		return "", err
	}
	return dir, nil
}

// MetricsInput derives the metrics for a report; used for metrics.prom and Pushgateway alike.
func MetricsInput(r *Report) metrics.Input {
	failed := 0
	for _, c := range r.Checks {
		if c.Status == "fail" || c.Status == "error" {
			failed++
		}
	}
	return metrics.Input{
		Drill:               r.Drill,
		Verdict:             string(r.Verdict),
		RTOSeconds:          r.Measured.RTOSeconds,
		BackupAgeSeconds:    r.Measured.BackupAgeSeconds,
		RTOObjectiveSeconds: r.Objectives.RTOSeconds,
		RPOObjectiveSeconds: r.Objectives.RPOSeconds,
		ChecksFailed:        failed,
		Finished:            r.FinishedAt,
	}
}
