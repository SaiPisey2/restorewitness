// Package audit summarises a directory of signed evidence bundles for an auditor.
package audit

import (
	"crypto/ed25519"
	"encoding/json"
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

// RunStatus says how far a bundle was verified.
type RunStatus string

// RunStatus values.
const (
	Verified RunStatus = "verified"
	Unpinned RunStatus = "unpinned"
	Invalid  RunStatus = "invalid"
)

// Run is one verified or unpinned bundle.
type Run struct {
	ID                  string    `json:"id"`
	Drill               string    `json:"drill"`
	Verdict             string    `json:"verdict"`
	StartedAt           time.Time `json:"startedAt"`
	RTOSeconds          *float64  `json:"rtoSeconds"`
	BackupAgeSeconds    *float64  `json:"backupAgeSeconds"`
	RTOObjectiveSeconds float64   `json:"rtoObjectiveSeconds"`
	Status              RunStatus `json:"status"`
	Ephemeral           bool      `json:"ephemeral"`
}

// DrillSummary aggregates the verified and unpinned runs of one drill.
type DrillSummary struct {
	Drill               string   `json:"drill"`
	Runs                int      `json:"runs"`
	Pass                int      `json:"pass"`
	Fail                int      `json:"fail"`
	Error               int      `json:"error"`
	PassRate            float64  `json:"passRate"`
	Last                Run      `json:"last"`
	RTOMin              *float64 `json:"rtoMinSeconds"`
	RTOMedian           *float64 `json:"rtoMedianSeconds"`
	RTOMax              *float64 `json:"rtoMaxSeconds"`
	RTOObjectiveSeconds float64  `json:"rtoObjectiveSeconds"`
	MaxBackupAgeSeconds *float64 `json:"maxBackupAgeSeconds"`
	LongestGapSeconds   *float64 `json:"longestGapSeconds"`
	RunsDetail          []Run    `json:"runsDetail"`
}

// InvalidRun is a bundle that failed verification; its report.json is not trusted.
type InvalidRun struct {
	ID       string   `json:"id"`
	Problems []string `json:"problems"`
}

// Summary is the audit result for a runs directory.
type Summary struct {
	GeneratedAt  time.Time      `json:"generatedAt"`
	RunsDir      string         `json:"runsDir"`
	Since        *time.Time     `json:"since"`
	Pinned       bool           `json:"pinned"`
	Fingerprint  string         `json:"fingerprint"`
	Drills       []DrillSummary `json:"drills"`
	Invalid      []InvalidRun   `json:"invalid"`
	Skipped      []string       `json:"skipped"`
	InvalidTotal int            `json:"invalidTotal"`
}

// Collect verifies every bundle under runsDir and aggregates the result.
// since limits valid runs to the last duration (0 means all); invalid bundles are always listed.
func Collect(runsDir string, since time.Duration, expect string, pub ed25519.PublicKey, now time.Time) (*Summary, error) {
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		return nil, err
	}
	s := &Summary{GeneratedAt: now, RunsDir: filepath.Base(filepath.Clean(runsDir)), Pinned: expect != "" || pub != nil,
		Drills: []DrillSummary{}, Invalid: []InvalidRun{}, Skipped: []string{}}
	switch {
	case expect != "":
		s.Fingerprint = expect
	case pub != nil:
		s.Fingerprint = evidence.Fingerprint(pub)
	}
	var cutoff time.Time
	if since > 0 {
		cutoff = now.Add(-since)
		s.Since = &cutoff
	}
	byDrill := map[string][]Run{}
	seen := map[[2]string]string{}
	for _, e := range entries {
		dir, ok := bundleDir(runsDir, e.Name())
		if !ok {
			if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
				s.Skipped = append(s.Skipped, e.Name())
			}
			continue
		}
		res, err := evidence.Verify(dir, expect, pub)
		if err != nil {
			s.Skipped = append(s.Skipped, e.Name())
			continue
		}
		problems := res.Problems
		var rep *report.Report
		if res.OK {
			if rep, err = readReport(dir); err != nil {
				problems = []string{err.Error()}
			}
		}
		if rep != nil && len(problems) == 0 {
			if !strings.HasPrefix(e.Name(), rep.Drill+"-") || !strings.HasSuffix(e.Name(), "-"+rep.RunID) {
				problems = []string{"directory name does not match the signed report (drill/run id)"}
			} else if first, dup := seen[[2]string{rep.Drill, rep.RunID}]; dup {
				problems = []string{"duplicate of " + first}
			} else {
				seen[[2]string{rep.Drill, rep.RunID}] = e.Name()
			}
		}
		if len(problems) > 0 {
			s.Invalid = append(s.Invalid, InvalidRun{ID: e.Name(), Problems: problems})
			continue
		}
		if since > 0 && !rep.StartedAt.IsZero() && rep.StartedAt.Before(cutoff) {
			continue
		}
		st := Unpinned
		if s.Pinned {
			st = Verified
		}
		verdict := string(rep.Verdict)
		if rep.Verdict != report.Pass && rep.Verdict != report.Fail {
			verdict = string(report.Error)
		}
		byDrill[rep.Drill] = append(byDrill[rep.Drill], Run{ID: e.Name(), Drill: rep.Drill, Verdict: verdict, StartedAt: rep.StartedAt,
			RTOSeconds: rep.Measured.RTOSeconds, BackupAgeSeconds: rep.Measured.BackupAgeSeconds,
			RTOObjectiveSeconds: rep.Objectives.RTOSeconds, Status: st, Ephemeral: rep.EphemeralKey})
	}
	sort.Strings(s.Skipped)
	sort.Slice(s.Invalid, func(i, j int) bool { return s.Invalid[i].ID < s.Invalid[j].ID })
	s.InvalidTotal = len(s.Invalid)
	for name, runs := range byDrill {
		s.Drills = append(s.Drills, summarise(name, runs))
	}
	sort.Slice(s.Drills, func(i, j int) bool { return s.Drills[i].Drill < s.Drills[j].Drill })
	return s, nil
}

// bundleDir mirrors the mcpserver rule: plain names, real directories, no symlinks.
func bundleDir(runsDir, name string) (string, bool) {
	if !runIDRe.MatchString(name) || name == "." || name == ".." {
		return "", false
	}
	dir := filepath.Join(runsDir, name)
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() {
		return "", false
	}
	return dir, true
}

func readReport(dir string) (*report.Report, error) {
	b, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		return nil, fmt.Errorf("report.json unreadable: %w", err)
	}
	var r report.Report
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("report.json unreadable: %w", err)
	}
	return &r, nil
}

func summarise(name string, runs []Run) DrillSummary {
	sort.SliceStable(runs, func(i, j int) bool {
		if !runs[i].StartedAt.Equal(runs[j].StartedAt) {
			return runs[i].StartedAt.After(runs[j].StartedAt)
		}
		return strings.Compare(runs[i].ID, runs[j].ID) > 0
	})
	d := DrillSummary{Drill: name, Runs: len(runs), Last: runs[0], RTOObjectiveSeconds: runs[0].RTOObjectiveSeconds, RunsDetail: runs}
	var rtos []float64
	var passTimes []time.Time
	for _, r := range runs {
		switch r.Verdict {
		case string(report.Pass):
			d.Pass++
			passTimes = append(passTimes, r.StartedAt)
			if r.RTOSeconds != nil {
				rtos = append(rtos, *r.RTOSeconds)
			}
		case string(report.Fail):
			d.Fail++
		default:
			d.Error++
		}
		if r.BackupAgeSeconds != nil && (d.MaxBackupAgeSeconds == nil || *r.BackupAgeSeconds > *d.MaxBackupAgeSeconds) {
			v := *r.BackupAgeSeconds
			d.MaxBackupAgeSeconds = &v
		}
	}
	d.PassRate = float64(d.Pass) / float64(d.Runs)
	if len(rtos) > 0 {
		sort.Float64s(rtos)
		lo, hi, med := rtos[0], rtos[len(rtos)-1], rtos[len(rtos)/2]
		if len(rtos)%2 == 0 {
			med = (rtos[len(rtos)/2-1] + rtos[len(rtos)/2]) / 2
		}
		d.RTOMin, d.RTOMedian, d.RTOMax = &lo, &med, &hi
	}
	// passTimes is newest first
	for i := 0; i+1 < len(passTimes); i++ {
		g := passTimes[i].Sub(passTimes[i+1]).Seconds()
		if d.LongestGapSeconds == nil || g > *d.LongestGapSeconds {
			d.LongestGapSeconds = &g
		}
	}
	return d
}
