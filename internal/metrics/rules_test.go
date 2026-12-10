package metrics

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestRulesUseKnownMetrics(t *testing.T) {
	out := string(Render(Input{Drill: "d", RTOSeconds: new(float64), BackupAgeSeconds: new(float64)}))
	known := map[string]bool{}
	for _, m := range regexp.MustCompile(`# TYPE (restorewitness_\w+) `).FindAllStringSubmatch(out, -1) {
		known[m[1]] = true
	}
	if len(known) != 8 {
		t.Fatalf("expected 8 known metrics, got %d", len(known))
	}
	for _, path := range []string{"../../deploy/monitoring/prometheus-rules.yaml", "../../deploy/monitoring/grafana-dashboard.json"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		tokens := regexp.MustCompile(`restorewitness_\w+`).FindAllString(string(b), -1)
		if len(tokens) == 0 {
			t.Fatalf("%s: no restorewitness_ metrics found", path)
		}
		for _, tok := range tokens {
			if !known[tok] {
				t.Errorf("%s: unknown metric %q", path, strings.TrimSpace(tok))
			}
		}
	}
}

func TestRuleNames(t *testing.T) {
	b, err := os.ReadFile("../../deploy/monitoring/prometheus-rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range regexp.MustCompile(`- alert: (\w+)`).FindAllStringSubmatch(string(b), -1) {
		names = append(names, m[1])
	}
	if got := strings.Join(names, ","); got != "RestoreDrillFailed,RestoreDrillStale,RestoreDrillRTOExceeded,RestoreDrillBackupTooOld" {
		t.Errorf("alerts %s", got)
	}
	failed := string(b)[strings.Index(string(b), "RestoreDrillFailed"):strings.Index(string(b), "RestoreDrillStale")]
	if strings.Contains(failed, "$value") || !strings.Contains(failed, "restorewitness_checks_failed") {
		t.Errorf("RestoreDrillFailed must point at restorewitness_checks_failed, not $value:\n%s", failed)
	}
}
