package report

import (
	"fmt"
	"strings"
)

func fmtSecs(v *float64) string {
	if v == nil {
		return "not measured"
	}
	return fmt.Sprintf("%.1fs", *v)
}

func flatten(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " ")
}

func cell(s string) string {
	return flatten(strings.ReplaceAll(s, "|", `\|`))
}

func section(b *strings.Builder, title string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "\n## %s\n\n", title)
	for _, it := range items {
		fmt.Fprintf(b, "- %s\n", flatten(it))
	}
}

// RenderMarkdown renders the auditor-readable report.md.
func RenderMarkdown(r *Report) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# Restore drill %s: %s\n\n", r.Drill, r.Verdict)
	fmt.Fprintf(&b, "- Run ID: %s\n- Tool version: %s\n- Cluster: %s (%s)\n", r.RunID, r.ToolVersion, r.Cluster.Server, r.Cluster.ID)
	fmt.Fprintf(&b, "- Backup: %s (%s)\n- Restore: %s (%s)\n", r.Backup.Name, r.Backup.Phase, r.Restore.Name, r.Restore.Phase)
	fmt.Fprintf(&b, "- Started: %s\n- Finished: %s\n", r.StartedAt.UTC().Format("2006-01-02T15:04:05Z"), r.FinishedAt.UTC().Format("2006-01-02T15:04:05Z"))

	b.WriteString("\n## Objectives\n\n| Objective | Target | Measured |\n|---|---|---|\n")
	fmt.Fprintf(&b, "| RTO | %.1fs | %s |\n", r.Objectives.RTOSeconds, fmtSecs(r.Measured.RTOSeconds))
	fmt.Fprintf(&b, "| RPO (backup age) | %.1fs | %s |\n", r.Objectives.RPOSeconds, fmtSecs(r.Measured.BackupAgeSeconds))

	b.WriteString("\n## Checks\n\n| Check | Type | Status | Attempts | Duration | Message |\n|---|---|---|---|---|---|\n")
	for _, c := range r.Checks {
		fmt.Fprintf(&b, "| %s | %s | %s | %d | %.1fs | %s |\n", cell(c.Name), cell(c.Type), cell(c.Status), c.Attempts, c.DurationSeconds, cell(c.Message))
	}
	if len(r.Checks) == 0 {
		b.WriteString("| (none) | | | | | |\n")
	}

	section(&b, "Reasons", r.Reasons)
	section(&b, "Warnings", r.Warnings)
	section(&b, "Compliance", r.Compliance)

	b.WriteString("\n## How to verify\n\n")
	if r.EphemeralKey {
		b.WriteString("This run was signed with an ephemeral key, so no operator can vouch for it.\n\n")
	}
	b.WriteString("```\nrestorewitness verify <dir> --expect <fingerprint published by the drill operator>\n```\n\n")
	if r.Fingerprint != "" {
		fmt.Fprintf(&b, "Signed by (self-reported): %s\n\n", r.Fingerprint)
	}
	b.WriteString("Do not pin from this file; get the fingerprint from the operator out of band.\n")
	return []byte(b.String())
}
