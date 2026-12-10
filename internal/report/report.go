// Package report defines the drill report model and its renderings.
package report

import (
	"encoding/json"
	"time"
)

// Schema identifies the report.json format.
const Schema = "restorewitness.dev/report/v1"

// Verdict is the overall drill outcome.
type Verdict string

// Verdict values.
const (
	Pass  Verdict = "PASS"
	Fail  Verdict = "FAIL"
	Error Verdict = "ERROR"
)

// CheckResult is the outcome of one check. Status is pass|fail|error|skipped.
type CheckResult struct {
	Name            string  `json:"name"`
	Type            string  `json:"type"`
	Status          string  `json:"status"`
	Message         string  `json:"message,omitempty"`
	Stdout          string  `json:"stdout,omitempty"`
	StdoutSHA256    string  `json:"stdoutSha256,omitempty"`
	Stderr          string  `json:"stderr,omitempty"`
	ExitCode        *int    `json:"exitCode,omitempty"`
	HTTPStatus      *int    `json:"httpStatus,omitempty"`
	Attempts        int     `json:"attempts"`
	DurationSeconds float64 `json:"durationSeconds"`
}

// Cluster identifies the cluster the drill ran against.
type Cluster struct {
	Server string `json:"server"`
	ID     string `json:"id"`
}

// Backup describes the Velero backup that was restored.
type Backup struct {
	Name                string     `json:"name"`
	Phase               string     `json:"phase"`
	CompletionTimestamp *time.Time `json:"completionTimestamp"`
}

// Restore describes the Velero restore.
type Restore struct {
	Name       string     `json:"name"`
	Phase      string     `json:"phase"`
	Warnings   int        `json:"warnings"`
	Errors     int        `json:"errors"`
	StartedAt  *time.Time `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
}

// Objectives are the configured RTO and RPO.
type Objectives struct {
	RTOSeconds float64 `json:"rtoSeconds"`
	RPOSeconds float64 `json:"rpoSeconds"`
}

// Measured holds the observed RTO and backup age; nil means not measured.
type Measured struct {
	RTOSeconds       *float64 `json:"rtoSeconds"`
	BackupAgeSeconds *float64 `json:"backupAgeSeconds"`
}

// Report is the full drill result serialised as report.json.
type Report struct {
	Schema            string            `json:"schema"`
	Drill             string            `json:"drill"`
	RunID             string            `json:"runID"`
	ToolVersion       string            `json:"toolVersion"`
	Cluster           Cluster           `json:"cluster"`
	Backup            Backup            `json:"backup"`
	Restore           Restore           `json:"restore"`
	SandboxNamespaces map[string]string `json:"sandboxNamespaces"`
	Checks            []CheckResult     `json:"checks"`
	Objectives        Objectives        `json:"objectives"`
	Measured          Measured          `json:"measured"`
	Verdict           Verdict           `json:"verdict"`
	Reasons           []string          `json:"reasons"`
	Warnings          []string          `json:"warnings"`
	Compliance        []string          `json:"compliance"`
	StartedAt         time.Time         `json:"startedAt"`
	FinishedAt        time.Time         `json:"finishedAt"`
	EphemeralKey      bool              `json:"ephemeralKey"`

	// Fingerprint is shown in report.md only; WriteBundle fills it from the signing key.
	Fingerprint string `json:"-"`
}

// MarshalJSON renders nil slices and maps as [] and {}.
func (r Report) MarshalJSON() ([]byte, error) {
	type plain Report
	p := plain(r)
	if p.SandboxNamespaces == nil {
		p.SandboxNamespaces = map[string]string{}
	}
	if p.Checks == nil {
		p.Checks = []CheckResult{}
	}
	if p.Reasons == nil {
		p.Reasons = []string{}
	}
	if p.Warnings == nil {
		p.Warnings = []string{}
	}
	if p.Compliance == nil {
		p.Compliance = []string{}
	}
	return json.Marshal(p)
}
