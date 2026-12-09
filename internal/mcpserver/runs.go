package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/evidence"
	"github.com/SaiPisey2/restorewitness/internal/report"
)

var runIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// RunSummary is one row of the run history.
type RunSummary struct {
	ID               string    `json:"id"`
	Drill            string    `json:"drill"`
	Verdict          string    `json:"verdict"`
	StartedAt        time.Time `json:"startedAt"`
	RTOSeconds       *float64  `json:"rtoSeconds"`
	BackupAgeSeconds *float64  `json:"backupAgeSeconds"`
}

// runDir resolves id to a real directory directly under runsDir.
func runDir(runsDir, id string) (string, error) {
	invalid := fmt.Errorf("invalid run id %q", id)
	if !runIDRe.MatchString(id) || id == "." || id == ".." {
		return "", invalid
	}
	dir := filepath.Join(runsDir, id)
	if filepath.Dir(dir) != filepath.Clean(runsDir) {
		return "", invalid
	}
	// Lstat so a symlinked run dir pointing elsewhere is refused
	fi, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("run %q not found", id)
		}
		return "", err
	}
	if !fi.IsDir() {
		return "", invalid
	}
	return dir, nil
}

func readReport(dir string) (*report.Report, error) {
	b, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		return nil, err
	}
	var r report.Report
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("parse report.json: %w", err)
	}
	return &r, nil
}

// ListRuns returns the runs under runsDir, newest first.
func ListRuns(runsDir string) ([]RunSummary, error) {
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		return nil, err
	}
	out := []RunSummary{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir, err := runDir(runsDir, e.Name())
		if err != nil {
			continue
		}
		r, err := readReport(dir)
		if err != nil {
			continue
		}
		out = append(out, RunSummary{ID: e.Name(), Drill: r.Drill, Verdict: string(r.Verdict), StartedAt: r.StartedAt,
			RTOSeconds: r.Measured.RTOSeconds, BackupAgeSeconds: r.Measured.BackupAgeSeconds})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.After(out[j].StartedAt)
		}
		return strings.Compare(out[i].ID, out[j].ID) > 0
	})
	return out, nil
}

// GetRun returns the parsed report of one run.
func GetRun(runsDir, id string) (*report.Report, error) {
	dir, err := runDir(runsDir, id)
	if err != nil {
		return nil, err
	}
	return readReport(dir)
}

// VerifyRun verifies the evidence bundle of one run.
func VerifyRun(runsDir, id, expect string) (evidence.VerifyResult, error) {
	dir, err := runDir(runsDir, id)
	if err != nil {
		return evidence.VerifyResult{}, err
	}
	return evidence.Verify(dir, expect, nil)
}
