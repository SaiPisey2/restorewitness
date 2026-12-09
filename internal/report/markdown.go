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

func cell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " ")
}

func section(b *strings.Builder, title string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "\n## %s\n\n", title)
	for _, it := range items {
		fmt.Fprintf(b, "- %s\n", it)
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

	fp := r.Fingerprint
	if fp == "" {
		fp = "<fingerprint>"
	}
	b.WriteString("\n## How to verify\n\n")
	if r.EphemeralKey {
		b.WriteString("This run was signed with an ephemeral key; the fingerprint below is only as trustworthy as where you obtained it.\n\n")
	}
	fmt.Fprintf(&b, "```\nrestorewitness verify <bundle-dir> --expect %s\n```\n", fp)
	return []byte(b.String())
}
