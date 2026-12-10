// Package metrics renders Prometheus textfile output and pushes it to a Pushgateway.
package metrics

import (
	"fmt"
	"strings"
	"time"
)

// Input is the data behind metrics.prom.
type Input struct {
	Drill            string
	Verdict          string
	RTOSeconds       *float64
	BackupAgeSeconds *float64
	// Objectives are always emitted so alerts can compare measured values against them.
	RTOObjectiveSeconds float64
	RPOObjectiveSeconds float64
	ChecksFailed        int
	Finished            time.Time
}

func esc(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return strings.ReplaceAll(s, "\n", `\n`)
}

// Render returns the Prometheus text exposition for one drill run.
func Render(in Input) []byte {
	var b strings.Builder
	d := esc(in.Drill)
	head := func(name, help string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", name, help, name)
	}
	head("restorewitness_drill_success", "1 if the last drill passed, else 0.")
	ok := 0
	if in.Verdict == "PASS" {
		ok = 1
	}
	fmt.Fprintf(&b, "restorewitness_drill_success{drill=\"%s\"} %d\n", d, ok)

	head("restorewitness_drill_verdict", "Verdict of the last drill, one series per verdict.")
	for _, v := range []string{"PASS", "FAIL", "ERROR"} {
		n := 0
		if in.Verdict == v {
			n = 1
		}
		fmt.Fprintf(&b, "restorewitness_drill_verdict{drill=\"%s\",verdict=\"%s\"} %d\n", d, v, n)
	}

	if in.RTOSeconds != nil {
		head("restorewitness_rto_seconds", "Measured recovery time in seconds.")
		fmt.Fprintf(&b, "restorewitness_rto_seconds{drill=\"%s\"} %g\n", d, *in.RTOSeconds)
	}
	if in.BackupAgeSeconds != nil {
		head("restorewitness_backup_age_seconds", "Age of the restored backup in seconds.")
		fmt.Fprintf(&b, "restorewitness_backup_age_seconds{drill=\"%s\"} %g\n", d, *in.BackupAgeSeconds)
	}

	head("restorewitness_rto_objective_seconds", "Configured recovery time objective in seconds.")
	fmt.Fprintf(&b, "restorewitness_rto_objective_seconds{drill=\"%s\"} %g\n", d, in.RTOObjectiveSeconds)
	head("restorewitness_rpo_objective_seconds", "Configured recovery point objective in seconds.")
	fmt.Fprintf(&b, "restorewitness_rpo_objective_seconds{drill=\"%s\"} %g\n", d, in.RPOObjectiveSeconds)

	head("restorewitness_checks_failed", "Number of checks that failed or errored.")
	fmt.Fprintf(&b, "restorewitness_checks_failed{drill=\"%s\"} %d\n", d, in.ChecksFailed)
	head("restorewitness_last_run_timestamp_seconds", "Unix time the last drill finished.")
	fmt.Fprintf(&b, "restorewitness_last_run_timestamp_seconds{drill=\"%s\"} %d\n", d, in.Finished.Unix())
	return []byte(b.String())
}
