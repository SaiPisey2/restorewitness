// Package charts holds tests for the Helm chart.
package charts

import (
	"os/exec"
	"strings"
	"testing"
)

func render(t *testing.T, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not on PATH")
	}
	base := []string{"template", "../../charts/restorewitness", "--set", "drills.a\\.yaml=x"}
	out, err := exec.Command("helm", append(base, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	return string(out)
}

func TestGuardPoliciesUseReleaseServiceAccount(t *testing.T) {
	out := render(t, "--name-template", "nightly", "--namespace", "backups")
	want := "request.userInfo.username == 'system:serviceaccount:backups:nightly-restorewitness'"
	if n := strings.Count(out, want); n != 5 {
		t.Errorf("expected 5 matchConditions with %q, got %d", want, n)
	}
	if strings.Contains(out, "serviceaccount:restorewitness:restorewitness") {
		t.Error("default service account username leaked into the render")
	}
	for _, name := range []string{"nightly-restorewitness-sandbox-only", "nightly-restorewitness-restore-sandbox-only", "nightly-restorewitness-netpol-sandbox-only", "nightly-restorewitness-exec-sandbox-only", "nightly-restorewitness-portforward-sandbox-only"} {
		if !strings.Contains(out, "name: "+name+"\n") {
			t.Errorf("missing policy %s", name)
		}
	}
}

func TestGuardPoliciesCanBeDisabled(t *testing.T) {
	out := render(t, "--set", "guardPolicies.enabled=false")
	if strings.Contains(out, "ValidatingAdmissionPolicy") {
		t.Error("policies rendered with guardPolicies.enabled=false")
	}
}

func TestEvidencePVCKeptOnUninstall(t *testing.T) {
	out := render(t)
	i := strings.Index(out, "kind: PersistentVolumeClaim")
	if i < 0 {
		t.Fatal("no PersistentVolumeClaim rendered")
	}
	doc := out[i:]
	if j := strings.Index(doc, "\n---"); j >= 0 {
		doc = doc[:j]
	}
	if !strings.Contains(doc, "helm.sh/resource-policy: keep") {
		t.Errorf("evidence PVC lacks helm.sh/resource-policy: keep:\n%s", doc)
	}
}
