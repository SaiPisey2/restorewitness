package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	kfake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/SaiPisey2/restorewitness/internal/drill"
	"github.com/SaiPisey2/restorewitness/internal/sandbox"
	"github.com/SaiPisey2/restorewitness/internal/velero"
)

const cliDrill = `apiVersion: restorewitness.dev/v1alpha1
kind: Drill
metadata:
  name: orders-db
spec:
  velero:
    backup:
      name: nightly-1
  namespaces: [orders]
  objectives:
    rto: 50ms
    rpo: 24h
  checks:
    - name: rows-match
      exec:
        namespace: orders
        selector: "app=db"
        command: ["cat", "/data/rows.txt"]
        expect: {exitCode: 0, stdoutRegex: "^1000$"}
`

type cliExec struct{ stdout string }

func (f cliExec) Exec(context.Context, string, string, string, []string) ([]byte, []byte, int, error) {
	return []byte(f.stdout), nil, 0, nil
}

func readyPod(ns string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "db-0", Namespace: ns, Labels: map[string]string{"app": "db"}},
		Status:     corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}
}

func fakeCluster(t *testing.T) (*kfake.Clientset, *dynfake.FakeDynamicClient) {
	t.Helper()
	k := kfake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: "uid-1"}})
	b := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "velero.io/v1", "kind": "Backup",
		"metadata": map[string]any{"name": "nightly-1", "namespace": "velero"},
		"spec":     map[string]any{"includedNamespaces": []any{"orders"}},
		"status":   map[string]any{"phase": "Completed", "completionTimestamp": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)},
	}}
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{velero.BackupGVR: "BackupList", velero.RestoreGVR: "RestoreList"}, b)
	dyn.PrependReactor("create", "restores", func(a clienttesting.Action) (bool, runtime.Object, error) {
		u := a.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured)
		_ = unstructured.SetNestedField(u.Object, "Completed", "status", "phase")
		nm, _, _ := unstructured.NestedStringMap(u.Object, "spec", "namespaceMapping")
		for _, tgt := range nm {
			if _, err := k.CoreV1().Pods(tgt).Create(context.Background(), readyPod(tgt), metav1.CreateOptions{}); err != nil {
				t.Error(err)
			}
		}
		return false, nil, nil
	})
	return k, dyn
}

func useFakeDrill(t *testing.T, stdout string) {
	t.Helper()
	k, dyn := fakeCluster(t)
	prev := drillDeps
	drillDeps = func(string, string) (drill.Deps, error) {
		return drill.Deps{Kube: k, Dynamic: dyn, Mapper: meta.NewDefaultRESTMapper(nil), Exec: cliExec{stdout}, Server: "https://fake"}, nil
	}
	t.Cleanup(func() { drillDeps = prev })
}

func writeDrill(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "drill.yaml")
	if err := os.WriteFile(p, []byte(cliDrill), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func runMain(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

var lineRE = regexp.MustCompile(`(?m)^(PASS|FAIL|ERROR) orders-db rto=(\S+) backupAge=(\S+) bundle=(\S*)$`)

func TestDrillCmdPassEphemeral(t *testing.T) {
	useFakeDrill(t, "1000")
	out := t.TempDir()
	code, stdout, stderr := runMain("drill", "-f", writeDrill(t), "--out", out, "--timeout", "2s", "--interval", "5ms")
	if code != 0 {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	m := lineRE.FindStringSubmatch(stdout)
	if m == nil || m[1] != "PASS" || m[2] == "n/a" || m[4] == "" {
		t.Fatalf("verdict line: %q", stdout)
	}
	if !strings.Contains(stderr, "ephemeral") {
		t.Fatalf("stderr should note the ephemeral key: %q", stderr)
	}
	js, err := os.ReadFile(filepath.Join(m[4], "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep struct {
		EphemeralKey bool `json:"ephemeralKey"`
	}
	if err := json.Unmarshal(js, &rep); err != nil || !rep.EphemeralKey {
		t.Fatalf("ephemeralKey not recorded: %v %s", err, js)
	}
	if code, vout, _ := runMain("verify", m[4]); code != 0 {
		t.Fatalf("verify exit %d: %s", code, vout)
	}
}

func TestDrillCmdWithKey(t *testing.T) {
	useFakeDrill(t, "1000")
	dir := t.TempDir()
	if code, _, stderr := runMain("keygen", "--out", filepath.Join(dir, "rw")); code != 0 {
		t.Fatal(stderr)
	}
	code, stdout, stderr := runMain("drill", "-f", writeDrill(t), "--out", dir, "--key", filepath.Join(dir, "rw.key"), "--timeout", "2s", "--interval", "5ms")
	m := lineRE.FindStringSubmatch(stdout)
	if code != 0 || m == nil || strings.Contains(stderr, "ephemeral") {
		t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	if code, vout, _ := runMain("verify", m[4], "--pub", filepath.Join(dir, "rw.pub")); code != 0 {
		t.Fatalf("verify --pub exit %d: %s", code, vout)
	}
}

func TestDrillCmdFailIsSilentExit1(t *testing.T) {
	useFakeDrill(t, "999")
	code, stdout, stderr := runMain("drill", "-f", writeDrill(t), "--out", t.TempDir(), "--timeout", "100ms", "--interval", "5ms")
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if m := lineRE.FindStringSubmatch(stdout); m == nil || m[1] != "FAIL" || m[2] != "n/a" {
		t.Fatalf("verdict line: %q", stdout)
	}
	if strings.Contains(stderr, "error:") {
		t.Fatalf("FAIL must not print an error line: %q", stderr)
	}
	if !strings.Contains(stderr, "check rows-match fail") {
		t.Fatalf("reasons should go to stderr: %q", stderr)
	}
}

func TestDrillCmdConfigErrorExit3(t *testing.T) {
	useFakeDrill(t, "1000")
	p := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(p, []byte("apiVersion: nope\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runMain("drill", "-f", p); code != 3 || !strings.Contains(stderr, "apiVersion") {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
	if code, _, _ := runMain("drill"); code != 3 {
		t.Fatalf("missing -f: exit %d", code)
	}
	if code, _, _ := runMain("drill", "-f", writeDrill(t), "--interval", "0s"); code != 3 {
		t.Fatalf("zero interval: exit %d", code)
	}
}

func TestDrillCmdDryRun(t *testing.T) {
	useFakeDrill(t, "1000")
	out := filepath.Join(t.TempDir(), "runs")
	code, stdout, stderr := runMain("drill", "-f", writeDrill(t), "--out", out, "--dry-run")
	if code != 0 || !strings.Contains(stdout, "sandbox: orders -> rw-orders-") {
		t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("dry-run created %s", out)
	}
}

func TestDrillCmdClientErrorExit2(t *testing.T) {
	prev := drillDeps
	drillDeps = func(string, string) (drill.Deps, error) { return drill.Deps{}, errors.New("no cluster") }
	t.Cleanup(func() { drillDeps = prev })
	if code, _, stderr := runMain("drill", "-f", writeDrill(t), "--out", t.TempDir()); code != 2 || !strings.Contains(stderr, "no cluster") {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
}

func TestRunPrintsNonSilentErrors(t *testing.T) {
	code, _, stderr := runMain("verify")
	if code != 3 || !strings.HasPrefix(stderr, "error: ") {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
}

func useFakeSweep(t *testing.T, k kubernetes.Interface, dyn dynamic.Interface) {
	t.Helper()
	prev := sweepClients
	sweepClients = func(string, string) (kubernetes.Interface, dynamic.Interface, error) { return k, dyn, nil }
	t.Cleanup(func() { sweepClients = prev })
}

func TestSweepCmd(t *testing.T) {
	old := metav1.NewTime(time.Now().Add(-7 * time.Hour))
	mk := func() *kfake.Clientset {
		return kfake.NewSimpleClientset(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "rw-orders-abc123", CreationTimestamp: old, Labels: sandbox.Labels("d", "abc123")}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "orders", CreationTimestamp: old}},
		)
	}
	dyn := func() dynamic.Interface {
		r := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "velero.io/v1", "kind": "Restore",
			"metadata": map[string]any{"name": "rw-d-abc123", "namespace": "velero"}}}
		r.SetLabels(sandbox.Labels("d", "abc123"))
		r.SetCreationTimestamp(old)
		return dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{velero.RestoreGVR: "RestoreList"}, r)
	}

	k := mk()
	useFakeSweep(t, k, dyn())
	code, stdout, stderr := runMain("sweep", "--dry-run")
	if code != 0 || stdout != "would delete namespace rw-orders-abc123\nwould delete restore velero/rw-d-abc123\n" {
		t.Fatalf("dry-run exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	if _, err := k.CoreV1().Namespaces().Get(context.Background(), "rw-orders-abc123", metav1.GetOptions{}); err != nil {
		t.Fatal("dry-run deleted the namespace")
	}

	k = mk()
	useFakeSweep(t, k, dyn())
	code, stdout, _ = runMain("sweep", "--older-than", "6h")
	if code != 0 || stdout != "deleted namespace rw-orders-abc123\ndeleted restore velero/rw-d-abc123\n" {
		t.Fatalf("exit %d stdout %q", code, stdout)
	}
	if _, err := k.CoreV1().Namespaces().Get(context.Background(), "orders", metav1.GetOptions{}); err != nil {
		t.Fatal("sweep touched a non-sandbox namespace")
	}

	k = mk()
	k.PrependReactor("list", "namespaces", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("forbidden")
	})
	useFakeSweep(t, k, dyn())
	if code, _, stderr := runMain("sweep"); code != 2 || !strings.Contains(stderr, "forbidden") {
		t.Fatalf("api error exit %d stderr %q", code, stderr)
	}
	if code, _, _ := runMain("sweep", "--older-than", "0s"); code != 3 {
		t.Fatalf("zero older-than exit %d", code)
	}
}

func TestDrillHelpDocumentsInterrupt(t *testing.T) {
	_, stdout, _ := runMain("drill", "--help")
	if !strings.Contains(stdout, "A second Ctrl-C does not abort cleanup") {
		t.Fatalf("help:\n%s", stdout)
	}
}

func TestDrillCmdNotifyEnvFallbackAndFlagWins(t *testing.T) {
	useFakeDrill(t, "999")
	var envHits, flagHits atomic.Int32
	envSrv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { envHits.Add(1) }))
	defer envSrv.Close()
	flagSrv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { flagHits.Add(1) }))
	defer flagSrv.Close()
	t.Setenv("RESTOREWITNESS_NOTIFY_WEBHOOK", envSrv.URL)
	t.Setenv("RESTOREWITNESS_NOTIFY_SLACK", envSrv.URL)

	args := []string{"drill", "-f", writeDrill(t), "--out", t.TempDir(), "--timeout", "100ms", "--interval", "5ms"}
	if code, _, stderr := runMain(args...); code != 1 || envHits.Load() != 2 {
		t.Fatalf("env fallback: exit %d hits %d stderr %s", code, envHits.Load(), stderr)
	}
	if code, _, _ := runMain(append(args, "--notify-webhook", flagSrv.URL)...); code != 1 || flagHits.Load() != 1 || envHits.Load() != 3 {
		t.Fatalf("flag must win over env: exit %d flag %d env %d", code, flagHits.Load(), envHits.Load())
	}
}

func TestDrillCmdNotifyOnInvalidExit3(t *testing.T) {
	useFakeDrill(t, "1000")
	code, _, stderr := runMain("drill", "-f", writeDrill(t), "--out", t.TempDir(), "--notify-on", "sometimes")
	if code != 3 || !strings.Contains(stderr, "--notify-on") {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
	t.Setenv("RESTOREWITNESS_NOTIFY_SLACK", "")
	useFakeDrill(t, "1000")
	if code, _, stderr := runMain("drill", "-f", writeDrill(t), "--out", t.TempDir(), "--notify-on", "always", "--timeout", "2s", "--interval", "5ms"); code != 0 {
		t.Fatalf("always without targets: exit %d %s", code, stderr)
	}
}

func TestDrillCmdDryRunNeverNotifies(t *testing.T) {
	useFakeDrill(t, "1000")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	if code, _, stderr := runMain("drill", "-f", writeDrill(t), "--dry-run", "--notify-webhook", srv.URL, "--notify-on", "always"); code != 0 || hits.Load() != 0 {
		t.Fatalf("exit %d hits %d %s", code, hits.Load(), stderr)
	}
}

func writeNamed(t *testing.T, dir, file, name string) string {
	t.Helper()
	p := filepath.Join(dir, file)
	body := strings.Replace(cliDrill, "name: orders-db", "name: "+name, 1)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadDrillsDirSorted(t *testing.T) {
	dir := t.TempDir()
	writeNamed(t, dir, "b.yaml", "bravo")
	writeNamed(t, dir, "a.yml", "alpha")
	writeNamed(t, dir, "c.yaml", "charlie")
	writeNamed(t, dir, "notes.txt", "ignored")
	if err := os.Mkdir(filepath.Join(dir, "sub.yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	ds, err := loadDrills([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range ds {
		got = append(got, d.Metadata.Name)
	}
	if strings.Join(got, ",") != "alpha,bravo,charlie" {
		t.Fatalf("order %v", got)
	}
	empty := t.TempDir()
	if _, err := loadDrills([]string{empty}); err == nil || err.Error() != "no drill files in "+empty {
		t.Fatalf("empty dir: %v", err)
	}
}

func TestLoadDrillsDuplicateName(t *testing.T) {
	dir := t.TempDir()
	a := writeNamed(t, dir, "a.yaml", "same")
	b := writeNamed(t, dir, "b.yaml", "same")
	if _, err := loadDrills([]string{a, b}); err == nil || err.Error() != "duplicate drill name same in "+b {
		t.Fatalf("got %v", err)
	}
	if _, err := loadDrills([]string{a, a}); err == nil || !strings.Contains(err.Error(), "duplicate drill name same") {
		t.Fatalf("same file twice: %v", err)
	}
}

func TestDrillMultiValidatesAllFirst(t *testing.T) {
	dir := t.TempDir()
	good := writeNamed(t, dir, "good.yaml", "good")
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("apiVersion: nope\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	prev := drillDeps
	drillDeps = func(string, string) (drill.Deps, error) {
		calls.Add(1)
		return drill.Deps{}, errors.New("must not be called")
	}
	t.Cleanup(func() { drillDeps = prev })
	code, stdout, stderr := runMain("drill", "-f", good, "-f", bad, "--out", t.TempDir())
	if code != 3 || calls.Load() != 0 || stdout != "" || !strings.Contains(stderr, "bad.yaml") {
		t.Fatalf("exit %d calls %d stdout %q stderr %q", code, calls.Load(), stdout, stderr)
	}
}

func TestDrillMultiRunsEachAndSharesClients(t *testing.T) {
	useFakeDrill(t, "1000")
	var calls atomic.Int32
	inner := drillDeps
	drillDeps = func(a, b string) (drill.Deps, error) { calls.Add(1); return inner(a, b) }
	dir := t.TempDir()
	writeNamed(t, dir, "a.yaml", "alpha")
	writeNamed(t, dir, "b.yaml", "bravo")
	code, stdout, stderr := runMain("drill", "-f", dir, "--out", t.TempDir(), "--timeout", "2s", "--interval", "5ms")
	if code != 0 || calls.Load() != 1 {
		t.Fatalf("exit %d calls %d stderr %s", code, calls.Load(), stderr)
	}
	if !strings.Contains(stdout, "PASS alpha ") || !strings.Contains(stdout, "PASS bravo ") ||
		strings.Index(stdout, "alpha") > strings.Index(stdout, "bravo") {
		t.Fatalf("stdout %q", stdout)
	}
}

func TestDrillMultiCancelledReportsNotRun(t *testing.T) {
	useFakeDrill(t, "1000")
	dir := t.TempDir()
	writeNamed(t, dir, "a.yaml", "alpha")
	writeNamed(t, dir, "b.yaml", "bravo")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	root := newRootCmd()
	var out, errb bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errb)
	root.SetArgs([]string{"drill", "-f", dir, "--out", t.TempDir(), "--timeout", "2s", "--interval", "5ms"})
	err := root.ExecuteContext(ctx)
	if exitCode(err) != 2 || !strings.Contains(out.String(), "NOT RUN alpha\n") || !strings.Contains(out.String(), "NOT RUN bravo\n") {
		t.Fatalf("err %v stdout %q stderr %q", err, out.String(), errb.String())
	}
}

func TestWorstExitCode(t *testing.T) {
	for _, c := range []struct {
		in   []int
		want int
	}{
		{nil, 0}, {[]int{0, 0}, 0}, {[]int{0, 1}, 1}, {[]int{1, 0, 1}, 1},
		{[]int{0, 2, 1}, 2}, {[]int{2, 0}, 2}, {[]int{1, 2}, 2},
	} {
		if got := worstExitCode(c.in); got != c.want {
			t.Errorf("%v: got %d want %d", c.in, got, c.want)
		}
	}
}
