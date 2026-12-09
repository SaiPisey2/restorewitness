package drill

import (
	"fmt"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/report"
)

// DecisionInput is everything the verdict depends on.
type DecisionInput struct {
	Fatal, RestorePhase                   string
	RestoreTimedOut, AllowPartial         bool
	Checks                                []report.CheckResult
	RTO                                   *time.Duration
	RTOObjective, BackupAge, RPOObjective time.Duration
}

// Decide returns the verdict and the reasons it is not PASS.
func Decide(in DecisionInput) (report.Verdict, []string) {
	if in.Fatal != "" {
		return report.Error, []string{in.Fatal}
	}
	var reasons []string
	switch {
	case in.RestoreTimedOut:
		reasons = append(reasons, "restore did not finish before timeout")
	case in.RestorePhase == "Completed":
	case in.RestorePhase == "PartiallyFailed":
		if !in.AllowPartial {
			reasons = append(reasons, "restore partially failed")
		}
	case in.RestorePhase == "":
		reasons = append(reasons, "restore phase unknown")
	default:
		reasons = append(reasons, "restore phase "+in.RestorePhase)
	}
	for _, c := range in.Checks {
		if c.Status != "pass" {
			reasons = append(reasons, fmt.Sprintf("check %s %s: %s", c.Name, c.Status, c.Message))
		}
	}
	if in.RTO != nil && *in.RTO > in.RTOObjective {
		reasons = append(reasons, fmt.Sprintf("RTO %s exceeds objective %s", *in.RTO, in.RTOObjective))
	}
	if in.BackupAge > in.RPOObjective {
		reasons = append(reasons, fmt.Sprintf("backup age %s exceeds RPO %s", in.BackupAge, in.RPOObjective))
	}
	// A PASS must rest on checks that actually ran and a measured RTO.
	if len(reasons) == 0 && len(in.Checks) == 0 {
		reasons = append(reasons, "no checks ran")
	}
	if len(reasons) == 0 && in.RTO == nil {
		reasons = append(reasons, "RTO not measured")
	}
	if len(reasons) > 0 {
		return report.Fail, reasons
	}
	return report.Pass, nil
}

// ExitCode maps a verdict to the process exit code.
func ExitCode(v report.Verdict) int {
	switch v {
	case report.Pass:
		return 0
	case report.Fail:
		return 1
	}
	return 2
}
