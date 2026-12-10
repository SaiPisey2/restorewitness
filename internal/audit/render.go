package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"strings"
	"time"
)

// RenderJSON renders the summary as indented JSON.
func RenderJSON(s *Summary) ([]byte, error) {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func secs(v *float64) string {
	if v == nil {
		return "-"
	}
	if *v < 10 {
		return fmt.Sprintf("%.1fs", *v)
	}
	return (time.Duration(*v * float64(time.Second))).Round(time.Second).String()
}

func ts(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.UTC().Format("2006-01-02 15:04:05Z")
}

// rate shows pass/runs with the percentage floored to one decimal, never reading 100% or 0% unless exact.
func rate(d DrillSummary) string {
	if d.Runs == 0 {
		return "-"
	}
	tenths := d.Pass * 1000 / d.Runs
	if d.Pass < d.Runs && tenths > 999 {
		tenths = 999
	}
	if d.Pass > 0 && tenths < 1 {
		tenths = 1
	}
	return fmt.Sprintf("%d/%d (%d.%d%%)", d.Pass, d.Runs, tenths/10, tenths%10)
}

func status(r Run) string {
	if r.Ephemeral {
		return string(r.Status) + ", ephemeral"
	}
	return string(r.Status)
}

func pinLine(s *Summary) string {
	if s.Pinned {
		return "pinned to " + s.Fingerprint
	}
	return "not pinned (bundles are checked against the key inside them)"
}

func sinceLine(s *Summary) string {
	if s.Since == nil {
		return "all runs"
	}
	return "runs since " + ts(*s.Since)
}

func cell(v string) string {
	return strings.NewReplacer("|", `\|`, "\n", " ", "\r", " ").Replace(v)
}

const verifyNote = "To check this report, run `restorewitness verify <bundle> --expect <fingerprint from the operator>` on any bundle directory. Get the fingerprint from the people who run the drills, not from this report."

// RenderMarkdown renders the summary as Markdown.
func RenderMarkdown(s *Summary) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "# restorewitness evidence report\n\nGenerated %s. Runs directory: %s. Key: %s. Scope: %s.\n\n", ts(s.GeneratedAt), cell(s.RunsDir), pinLine(s), sinceLine(s))
	b.WriteString("## Summary\n\n| Drill | Runs | Pass | Fail | Error | Pass rate | Last run | Last verdict | RTO median | RTO objective | Longest gap between passes |\n|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, d := range s.Drills {
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %s | %s | %s | %s | %s | %s |\n", cell(d.Drill), d.Runs, d.Pass, d.Fail, d.Error, rate(d),
			ts(d.Last.StartedAt), cell(d.Last.Verdict), secs(d.RTOMedian), secs(&d.RTOObjectiveSeconds), secs(d.LongestGapSeconds))
	}
	if len(s.Drills) == 0 {
		b.WriteString("| none | 0 | 0 | 0 | 0 | - | - | - | - | - | - |\n")
	}
	for _, d := range s.Drills {
		fmt.Fprintf(&b, "\n## Drill %s\n\nRTO min %s, median %s, max %s. Max backup age %s.\n\n| Started | Verdict | RTO | Backup age | Evidence | Bundle |\n|---|---|---|---|---|---|\n",
			cell(d.Drill), secs(d.RTOMin), secs(d.RTOMedian), secs(d.RTOMax), secs(d.MaxBackupAgeSeconds))
		for _, r := range d.RunsDetail {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", ts(r.StartedAt), cell(r.Verdict), secs(r.RTOSeconds), secs(r.BackupAgeSeconds), cell(status(r)), cell(r.ID))
		}
	}
	b.WriteString("\n## Invalid evidence\n\n")
	if len(s.Invalid) == 0 {
		b.WriteString("None.\n")
	} else {
		b.WriteString("These bundles failed verification. They are not counted in any drill above.\n\n| Bundle | Problems |\n|---|---|\n")
		for _, iv := range s.Invalid {
			fmt.Fprintf(&b, "| %s | %s |\n", cell(iv.ID), cell(strings.Join(iv.Problems, "; ")))
		}
	}
	if len(s.Skipped) > 0 {
		b.WriteString("\n## Skipped entries\n\nThese entries were not read (symlink, unsafe name or unreadable):\n\n")
		for _, n := range s.Skipped {
			fmt.Fprintf(&b, "- %s\n", cell(n))
		}
	}
	fmt.Fprintf(&b, "\n## How to check this report\n\n%s\n", verifyNote)
	return b.Bytes()
}

var htmlTmpl = template.Must(template.New("report").Funcs(template.FuncMap{
	"secs": secs, "ts": ts, "rate": rate, "status": status, "pin": pinLine, "since": sinceLine,
	"objective": func(v float64) string { return secs(&v) },
	"join":      func(p []string) string { return strings.Join(p, "; ") },
}).Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>restorewitness evidence report</title>
<style>
body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;max-width:60rem;margin:2rem auto;padding:0 1rem;line-height:1.5;color:#1a1a1a;background:#fff}
table{border-collapse:collapse;width:100%;margin:.5rem 0 1.5rem;font-size:.9rem}
th,td{border:1px solid #888;padding:.3rem .5rem;text-align:left;vertical-align:top;overflow-wrap:anywhere}
th{background:#eee}
code{font-family:ui-monospace,Menlo,Consolas,monospace;font-size:.9em}
.bad{color:#a00;font-weight:600}
@media (prefers-color-scheme:dark){body{color:#e8e8e8;background:#161616}th{background:#2a2a2a}th,td{border-color:#666}.bad{color:#ff8080}}
@media print{body{max-width:none;margin:0}}
</style></head><body>
<h1>restorewitness evidence report</h1>
<p>Generated {{ts .GeneratedAt}}. Runs directory: <code>{{.RunsDir}}</code>. Key: {{pin .}}. Scope: {{since .}}.</p>
<h2>Summary</h2>
<table><tr><th>Drill</th><th>Runs</th><th>Pass</th><th>Fail</th><th>Error</th><th>Pass rate</th><th>Last run</th><th>Last verdict</th><th>RTO median</th><th>RTO objective</th><th>Longest gap between passes</th></tr>
{{range .Drills}}<tr><td>{{.Drill}}</td><td>{{.Runs}}</td><td>{{.Pass}}</td><td>{{.Fail}}</td><td>{{.Error}}</td><td>{{rate .}}</td><td>{{ts .Last.StartedAt}}</td><td>{{.Last.Verdict}}</td><td>{{secs .RTOMedian}}</td><td>{{objective .RTOObjectiveSeconds}}</td><td>{{secs .LongestGapSeconds}}</td></tr>
{{else}}<tr><td colspan="11">No runs.</td></tr>
{{end}}</table>
{{range .Drills}}<h2>Drill {{.Drill}}</h2>
<p>RTO min {{secs .RTOMin}}, median {{secs .RTOMedian}}, max {{secs .RTOMax}}. Max backup age {{secs .MaxBackupAgeSeconds}}.</p>
<table><tr><th>Started</th><th>Verdict</th><th>RTO</th><th>Backup age</th><th>Evidence</th><th>Bundle</th></tr>
{{range .RunsDetail}}<tr><td>{{ts .StartedAt}}</td><td>{{.Verdict}}</td><td>{{secs .RTOSeconds}}</td><td>{{secs .BackupAgeSeconds}}</td><td>{{status .}}</td><td><code>{{.ID}}</code></td></tr>
{{end}}</table>
{{end}}<h2>Invalid evidence</h2>
{{if .Invalid}}<p class="bad">These bundles failed verification. They are not counted in any drill above.</p>
<table><tr><th>Bundle</th><th>Problems</th></tr>
{{range .Invalid}}<tr><td><code>{{.ID}}</code></td><td>{{join .Problems}}</td></tr>
{{end}}</table>
{{else}}<p>None.</p>
{{end}}{{if .Skipped}}<h2>Skipped entries</h2>
<p>These entries were not read (symlink, unsafe name or unreadable):</p>
<ul>{{range .Skipped}}<li><code>{{.}}</code></li>{{end}}</ul>
{{end}}<h2>How to check this report</h2>
<p>Run <code>restorewitness verify &lt;bundle&gt; --expect &lt;fingerprint from the operator&gt;</code> on any bundle directory. Get the fingerprint from the people who run the drills, not from this report.</p>
</body></html>
`))

// RenderHTML renders the summary as one self-contained HTML file.
func RenderHTML(s *Summary) ([]byte, error) {
	var b bytes.Buffer
	if err := htmlTmpl.Execute(&b, s); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
