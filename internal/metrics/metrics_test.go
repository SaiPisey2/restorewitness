package metrics

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func f64(v float64) *float64 { return &v }

const golden = `# HELP restorewitness_drill_success 1 if the last drill passed, else 0.
# TYPE restorewitness_drill_success gauge
restorewitness_drill_success{drill="pg"} 0
# HELP restorewitness_drill_verdict Verdict of the last drill, one series per verdict.
# TYPE restorewitness_drill_verdict gauge
restorewitness_drill_verdict{drill="pg",verdict="PASS"} 0
restorewitness_drill_verdict{drill="pg",verdict="FAIL"} 1
restorewitness_drill_verdict{drill="pg",verdict="ERROR"} 0
# HELP restorewitness_rto_seconds Measured recovery time in seconds.
# TYPE restorewitness_rto_seconds gauge
restorewitness_rto_seconds{drill="pg"} 712.5
# HELP restorewitness_backup_age_seconds Age of the restored backup in seconds.
# TYPE restorewitness_backup_age_seconds gauge
restorewitness_backup_age_seconds{drill="pg"} 90
# HELP restorewitness_rto_objective_seconds Configured recovery time objective in seconds.
# TYPE restorewitness_rto_objective_seconds gauge
restorewitness_rto_objective_seconds{drill="pg"} 900
# HELP restorewitness_rpo_objective_seconds Configured recovery point objective in seconds.
# TYPE restorewitness_rpo_objective_seconds gauge
restorewitness_rpo_objective_seconds{drill="pg"} 86400
# HELP restorewitness_checks_failed Number of checks that failed or errored.
# TYPE restorewitness_checks_failed gauge
restorewitness_checks_failed{drill="pg"} 2
# HELP restorewitness_last_run_timestamp_seconds Unix time the last drill finished.
# TYPE restorewitness_last_run_timestamp_seconds gauge
restorewitness_last_run_timestamp_seconds{drill="pg"} 1767324000
`

func TestRenderObjectives(t *testing.T) {
	got := string(Render(Input{Drill: "pg", Verdict: "FAIL", RTOSeconds: f64(712.5), BackupAgeSeconds: f64(90),
		RTOObjectiveSeconds: 900, RPOObjectiveSeconds: 86400, ChecksFailed: 2, Finished: time.Unix(1767324000, 0)}))
	if got != golden {
		t.Errorf("mismatch:\n%s", got)
	}
}

func TestMetricsNoRTOWhenNil(t *testing.T) {
	got := string(Render(Input{Drill: "pg", Verdict: "ERROR"}))
	if strings.Contains(got, "restorewitness_rto_seconds") || strings.Contains(got, "restorewitness_backup_age_seconds") {
		t.Errorf("unexpected series:\n%s", got)
	}
	if !strings.Contains(got, `restorewitness_drill_verdict{drill="pg",verdict="ERROR"} 1`) {
		t.Errorf("verdict missing:\n%s", got)
	}
}

func TestPushPUT(t *testing.T) {
	var method, path, body string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, path, body = r.Method, r.URL.EscapedPath(), string(b)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	if err := Push(context.Background(), srv.Client(), srv.URL+"/", "pg", []byte("x 1\n")); err != nil {
		t.Fatal(err)
	}
	if method != "PUT" || path != "/metrics/job/restorewitness/drill/pg" || body != "x 1\n" {
		t.Errorf("got %s %s %q", method, path, body)
	}
	status = http.StatusInternalServerError
	if err := Push(context.Background(), srv.Client(), srv.URL, "pg", nil); err == nil {
		t.Error("500 should error")
	}
}
