package drill

import (
	"slices"
	"testing"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/report"
)

func dur(d time.Duration) *time.Duration { return &d }

func passing() []report.CheckResult {
	return []report.CheckResult{{Name: "a", Status: "pass"}, {Name: "b", Status: "pass"}}
}

func base() DecisionInput {
	return DecisionInput{
		RestorePhase: "Completed",
		Checks:       passing(),
		RTO:          dur(2 * time.Minute),
		RTOObjective: 15 * time.Minute,
		BackupAge:    time.Hour,
		RPOObjective: 24 * time.Hour,
	}
}

func TestDecide(t *testing.T) {
	cases := []struct {
		name    string
		mod     func(*DecisionInput)
		verdict report.Verdict
		reasons []string
	}{
		{"pass", func(*DecisionInput) {}, report.Pass, nil},
		{"fatal wins", func(in *DecisionInput) { in.Fatal = "get backup b1: not found"; in.RestorePhase = "" },
			report.Error, []string{"get backup b1: not found"}},
		{"restore timeout", func(in *DecisionInput) {
			in.RestoreTimedOut = true
			in.RestorePhase = "InProgress"
			in.RTO = nil
			in.Checks = []report.CheckResult{{Name: "a", Status: "skipped", Message: "restore did not complete"}}
		}, report.Fail, []string{"restore did not finish before timeout", "check a skipped: restore did not complete"}},
		{"restore failed", func(in *DecisionInput) {
			in.RestorePhase = "Failed"
			in.RTO = nil
			in.Checks = nil
		}, report.Fail, []string{"restore phase Failed"}},
		{"restore failed validation", func(in *DecisionInput) {
			in.RestorePhase = "FailedValidation"
			in.RTO = nil
			in.Checks = nil
		}, report.Fail, []string{"restore phase FailedValidation"}},
		{"partial not allowed", func(in *DecisionInput) { in.RestorePhase = "PartiallyFailed" },
			report.Fail, []string{"restore partially failed"}},
		{"partial allowed", func(in *DecisionInput) { in.RestorePhase = "PartiallyFailed"; in.AllowPartial = true },
			report.Pass, nil},
		{"check fail", func(in *DecisionInput) {
			in.Checks[1] = report.CheckResult{Name: "b", Status: "fail", Message: "stdout mismatch"}
			in.RTO = nil
		}, report.Fail, []string{"check b fail: stdout mismatch"}},
		{"check error", func(in *DecisionInput) {
			in.Checks[0] = report.CheckResult{Name: "a", Status: "error", Message: "list pods: boom"}
			in.RTO = nil
		}, report.Fail, []string{"check a error: list pods: boom"}},
		{"rto overrun", func(in *DecisionInput) { in.RTO = dur(20 * time.Minute) },
			report.Fail, []string{"RTO 20m0s exceeds objective 15m0s"}},
		{"rpo exceeded", func(in *DecisionInput) { in.BackupAge = 30 * time.Hour },
			report.Fail, []string{"backup age 30h0m0s exceeds RPO 24h0m0s"}},
		{"all bad at once", func(in *DecisionInput) {
			in.RTO = dur(20 * time.Minute)
			in.BackupAge = 30 * time.Hour
			in.RestorePhase = "PartiallyFailed"
		}, report.Fail, []string{"restore partially failed", "RTO 20m0s exceeds objective 15m0s", "backup age 30h0m0s exceeds RPO 24h0m0s"}},
		{"no checks never passes", func(in *DecisionInput) { in.Checks = nil },
			report.Fail, []string{"no checks ran"}},
		{"rto missing never passes", func(in *DecisionInput) { in.RTO = nil },
			report.Fail, []string{"RTO not measured"}},
		{"unknown phase never passes", func(in *DecisionInput) { in.RestorePhase = "" },
			report.Fail, []string{"restore phase unknown"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := base()
			in.Checks = passing()
			c.mod(&in)
			v, reasons := Decide(in)
			if v != c.verdict || !slices.Equal(reasons, c.reasons) {
				t.Fatalf("got %s %q, want %s %q", v, reasons, c.verdict, c.reasons)
			}
		})
	}
}

func TestExitCodeVerdict(t *testing.T) {
	for v, want := range map[report.Verdict]int{report.Pass: 0, report.Fail: 1, report.Error: 2, "": 2} {
		if got := ExitCode(v); got != want {
			t.Errorf("ExitCode(%q) = %d, want %d", v, got, want)
		}
	}
}
