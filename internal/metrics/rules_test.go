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
