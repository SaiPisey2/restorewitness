package drill

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/SaiPisey2/restorewitness/internal/config"
	"github.com/SaiPisey2/restorewitness/internal/evidence"
	"github.com/SaiPisey2/restorewitness/internal/notify"
	"github.com/SaiPisey2/restorewitness/internal/report"
	"github.com/SaiPisey2/restorewitness/internal/sandbox"
	"github.com/SaiPisey2/restorewitness/internal/velero"
)

const drillYAML = `apiVersion: restorewitness.dev/v1alpha1
kind: Drill
metadata:
  name: orders-db
spec:
  velero:
    backup:
      name: nightly-1
  namespaces: [orders]
  objectives:
    rto: %s
    rpo: 24h
  checks:
    - name: db-pod-ready
      podsReady: {namespace: orders, selector: "app=db"}
    - name: rows-match
      exec:
        namespace: orders
        selector: "app=db"
        command: ["sh", "-c", "wc -l < /data/rows.txt"]
        expect: {exitCode: 0, stdoutRegex: "^1000\\s*$"}
  compliance: ["SOC2:A1.3"]
`

func loadDrill(t *testing.T, rto string) *config.Drill {
	t.Helper()
	d, err := config.Parse(fmt.Appendf(nil, drillYAML, rto))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// fakeExec passes once passAfter has elapsed since the first call; until then it prints wrong output.
type fakeExec struct {
	mu        sync.Mutex
	stdout    string
	passAfter time.Duration
	first     time.Time
	calls     int
	nss       []string
}

func (f *fakeExec) Exec(_ context.Context, ns, _, _ string, _ []string) ([]byte, []byte, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.nss = append(f.nss, ns)
	if f.first.IsZero() {
		f.first = time.Now()
	}
	if time.Since(f.first) < f.passAfter {
		return []byte("0\n"), nil, 0, nil
	}
	return []byte(f.stdout), nil, 0, nil
}

type env struct {
	kube   *kfake.Clientset
	dyn    *dynfake.FakeDynamicClient
	exec   *fakeExec
	priv   ed25519.PrivateKey
	out    string
	stdout *bytes.Buffer
}

func backupObj(name string, completed time.Time) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "velero.io/v1",
		"kind":       "Backup",
		"metadata":   map[string]any{"name": name, "namespace": "velero"},
		"spec":       map[string]any{"includedNamespaces": []any{"orders"}},
		"status":     map[string]any{"phase": "Completed", "completionTimestamp": completed.UTC().Format(time.RFC3339)},
	}}
}

func readyPod(ns, name string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"app": "db"}},
		Status:     corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}
}

// newEnv builds fakes; on Restore create the reactor sets status.phase and "restores" a pod into each mapped sandbox.
func newEnv(t *testing.T, phase string, backups ...runtime.Object) *env {
	t.Helper()
	e := &env{
		kube: kfake.NewSimpleClientset(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: "cluster-uid-1"}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "orders", UID: "orders-uid", ResourceVersion: "7"}},
			readyPod("orders", "db-0"),
		),
		dyn: dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{velero.BackupGVR: "BackupList", velero.RestoreGVR: "RestoreList"}, backups...),
		exec:   &fakeExec{stdout: "1000\n"},
		out:    t.TempDir(),
		stdout: &bytes.Buffer{},
	}
	priv, err := evidence.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	e.priv = priv
	e.dyn.PrependReactor("create", "restores", func(a clienttesting.Action) (bool, runtime.Object, error) {
		u := a.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured)
		if err := unstructured.SetNestedField(u.Object, phase, "status", "phase"); err != nil {
			t.Error(err)
		}
		if phase == "Completed" || phase == "PartiallyFailed" {
			nm, _, _ := unstructured.NestedStringMap(u.Object, "spec", "namespaceMapping")
			for _, tgt := range nm {
				if _, err := e.kube.CoreV1().Pods(tgt).Create(context.Background(), readyPod(tgt, "db-0"), metav1.CreateOptions{}); err != nil {
					t.Error(err)
				}
			}
		}
		return false, nil, nil
	})
	return e
}

func (e *env) deps() Deps {
	return Deps{Kube: e.kube, Dynamic: e.dyn, Mapper: meta.NewDefaultRESTMapper(nil), Exec: e.exec, Server: "https://example:6443"}
}

func (e *env) opts() Options {
	return Options{
		Out: e.out, Key: e.priv, Timeout: 2 * time.Second, Interval: 5 * time.Millisecond,
		PollInterval: 5 * time.Millisecond, Version: "test", Stdout: e.stdout,
		Logger: slog.New(slog.DiscardHandler),
	}
}

func fp(priv ed25519.PrivateKey) string {
	return evidence.Fingerprint(priv.Public().(ed25519.PublicKey))
}

func verifyBundle(t *testing.T, dir string, priv ed25519.PrivateKey) {
	t.Helper()
	res, err := evidence.Verify(dir, fp(priv), nil)
	if err != nil || !res.OK {
		t.Fatalf("bundle does not verify: %v %+v", err, res)
	}
}

// assertCleaned checks no sandbox namespace and no Restore are left behind.
func assertCleaned(t *testing.T, e *env) {
	t.Helper()
	nss, err := e.kube.CoreV1().Namespaces().List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nss.Items {
		if strings.HasPrefix(n.Name, "rw-") {
			t.Errorf("sandbox namespace %s left behind", n.Name)
		}
	}
	rs, err := e.dyn.Resource(velero.RestoreGVR).Namespace("velero").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs.Items) != 0 {
		t.Errorf("restores left behind: %d", len(rs.Items))
	}
}

func hasReason(r *report.Report, sub string) bool {
	for _, s := range r.Reasons {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func TestRunPass(t *testing.T) {
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	r, dir, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), e.opts())
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != report.Pass || len(r.Reasons) != 0 {
		t.Fatalf("verdict %s reasons %q warnings %q", r.Verdict, r.Reasons, r.Warnings)
	}
	if ExitCode(r.Verdict) != 0 {
		t.Fatal("exit code")
	}
	if r.Measured.RTOSeconds == nil || *r.Measured.RTOSeconds <= 0 || r.Measured.BackupAgeSeconds == nil {
		t.Fatalf("measured %+v", r.Measured)
	}
	if age := *r.Measured.BackupAgeSeconds; age < 3590 || age > 3700 {
		t.Fatalf("backup age %v", age)
	}
	if r.Cluster.ID != "cluster-uid-1" || r.Cluster.Server != "https://example:6443" || r.ToolVersion != "test" {
		t.Fatalf("cluster/version %+v %s", r.Cluster, r.ToolVersion)
	}
	if r.Backup.Name != "nightly-1" || r.Restore.Phase != "Completed" || r.Restore.StartedAt == nil || r.Restore.FinishedAt == nil {
		t.Fatalf("backup %+v restore %+v", r.Backup, r.Restore)
	}
	if !strings.HasPrefix(r.Restore.Name, "rw-orders-db-") || r.SandboxNamespaces["orders"] == "" {
		t.Fatalf("restore %s sandbox %v", r.Restore.Name, r.SandboxNamespaces)
	}
	if len(r.Checks) != 2 || r.Checks[0].Status != "pass" || r.Checks[1].Status != "pass" || r.Checks[1].Type != "exec" {
		t.Fatalf("checks %+v", r.Checks)
	}
	if r.FinishedAt.IsZero() || r.FinishedAt.Before(r.StartedAt) || r.Fingerprint != fp(e.priv) {
		t.Fatalf("finished %v fingerprint %q", r.FinishedAt, r.Fingerprint)
	}
	if len(r.Compliance) != 1 || r.Objectives.RTOSeconds != 900 || r.Objectives.RPOSeconds != 86400 {
		t.Fatalf("compliance/objectives %v %+v", r.Compliance, r.Objectives)
	}
	verifyBundle(t, dir, e.priv)
	md, err := os.ReadFile(dir + "/report.md")
	if err != nil || !bytes.Contains(md, []byte(fp(e.priv))) {
		t.Fatalf("report.md lacks fingerprint: %v", err)
	}
	for _, ns := range e.exec.nss {
		if ns != r.SandboxNamespaces["orders"] {
			t.Fatalf("exec ran in %s", ns)
		}
	}
	assertCleaned(t, e)
}

func TestRunCheckFailExitFail(t *testing.T) {
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	e.exec.stdout = "999\n"
	opt := e.opts()
	opt.Timeout = 100 * time.Millisecond
	d := loadDrill(t, "50ms")
	r, dir, err := Run(context.Background(), d, e.deps(), opt)
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != report.Fail || ExitCode(r.Verdict) != 1 || !hasReason(r, "check rows-match fail") {
		t.Fatalf("verdict %s reasons %q", r.Verdict, r.Reasons)
	}
	if r.Measured.RTOSeconds != nil {
		t.Fatalf("rto must be null when checks never all passed, got %v", *r.Measured.RTOSeconds)
	}
	if r.Checks[1].Attempts < 2 {
		t.Fatalf("failing check should be retried, attempts=%d", r.Checks[1].Attempts)
	}
	verifyBundle(t, dir, e.priv)
	assertCleaned(t, e)
}

func TestRunBackupMissingErrorWritesBundle(t *testing.T) {
	e := newEnv(t, "Completed")
	r, dir, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), e.opts())
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != report.Error || ExitCode(r.Verdict) != 2 || !hasReason(r, "get backup nightly-1") {
		t.Fatalf("verdict %s reasons %q", r.Verdict, r.Reasons)
	}
	if dir == "" {
		t.Fatal("ERROR run must write a bundle")
	}
	verifyBundle(t, dir, e.priv)
	if r.Measured.BackupAgeSeconds != nil || r.Measured.RTOSeconds != nil || r.FinishedAt.IsZero() {
		t.Fatalf("measured %+v finished %v", r.Measured, r.FinishedAt)
	}
	for _, c := range r.Checks {
		if c.Status != "skipped" {
			t.Fatalf("check %s status %s, want skipped", c.Name, c.Status)
		}
	}
	for _, a := range e.kube.Actions() {
		if a.GetVerb() == "create" || a.GetVerb() == "delete" {
			t.Fatalf("unexpected write %s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}

func TestRunRestoreTimeoutCleansUp(t *testing.T) {
	e := newEnv(t, "InProgress", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	opt := e.opts()
	opt.Timeout = 50 * time.Millisecond
	shortCleanupWait(t, 100*time.Millisecond)
	start := time.Now()
	r, dir, err := Run(context.Background(), loadDrill(t, "100ms"), e.deps(), opt)
	if err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el < 100*time.Millisecond || el > 2*time.Second {
		t.Fatalf("timeout must be max(--timeout, rto)=100ms, took %v", el)
	}
	if r.Verdict != report.Fail || !hasReason(r, "restore did not finish before timeout") {
		t.Fatalf("verdict %s reasons %q", r.Verdict, r.Reasons)
	}
	if r.Restore.Phase != "InProgress" || r.Measured.RTOSeconds != nil {
		t.Fatalf("restore %+v measured %+v", r.Restore, r.Measured)
	}
	for _, c := range r.Checks {
		if c.Status != "skipped" || c.Attempts != 0 {
			t.Fatalf("check %+v should be skipped", c)
		}
	}
	if e.exec.calls != 0 {
		t.Fatal("no check may run after a restore timeout")
	}
	if !hasWarning(r, "still running at cleanup; sandbox may be recreated") {
		t.Fatalf("warnings %q", r.Warnings)
	}
	verifyBundle(t, dir, e.priv)
	assertCleaned(t, e)
}

func TestRunRTOOverrunRecorded(t *testing.T) {
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	e.exec.passAfter = 150 * time.Millisecond
	opt := e.opts()
	opt.Timeout = 3 * time.Second
	r, _, err := Run(context.Background(), loadDrill(t, "50ms"), e.deps(), opt)
	if err != nil {
		t.Fatal(err)
	}
	if r.Measured.RTOSeconds == nil || *r.Measured.RTOSeconds < 0.15 {
		t.Fatalf("real RTO must be recorded past the objective: %+v", r.Measured)
	}
	if r.Verdict != report.Fail || !hasReason(r, "exceeds objective 50ms") {
		t.Fatalf("verdict %s reasons %q", r.Verdict, r.Reasons)
	}
	for _, c := range r.Checks {
		if c.Status != "pass" {
			t.Fatalf("check %+v should pass after overrun", c)
		}
	}
}

func TestRunRPOExceeded(t *testing.T) {
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-48*time.Hour)))
	r, _, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), e.opts())
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != report.Fail || len(r.Reasons) != 1 || !hasReason(r, "exceeds RPO 24h0m0s") {
		t.Fatalf("verdict %s reasons %q", r.Verdict, r.Reasons)
	}
}

func TestRunDryRunNoWrites(t *testing.T) {
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	opt := e.opts()
	opt.DryRun = true
	opt.Out = e.out + "/runs"
	r, dir, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), opt)
	if err != nil {
		t.Fatal(err)
	}
	if dir != "" || r.Verdict == report.Error {
		t.Fatalf("dir %q verdict %s reasons %q", dir, r.Verdict, r.Reasons)
	}
	if _, err := os.Stat(opt.Out); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not create %s: %v", opt.Out, err)
	}
	for _, a := range append(e.kube.Actions(), e.dyn.Actions()...) {
		if v := a.GetVerb(); v != "get" && v != "list" {
			t.Fatalf("dry-run made a %s on %s", v, a.GetResource().Resource)
		}
	}
	out := e.stdout.String()
	for _, want := range []string{"nightly-1", "orders -> rw-orders-" + r.RunID, "rw-orders-db-" + r.RunID, "services", "networkpolicies.networking.k8s.io"} {
		if !strings.Contains(out, want) {
			t.Errorf("plan lacks %q:\n%s", want, out)
		}
	}
	if e.exec.calls != 0 {
		t.Fatal("dry-run ran checks")
	}
}

func TestRunDryRunGateErrorNoBundle(t *testing.T) {
	e := newEnv(t, "Completed")
	opt := e.opts()
	opt.DryRun = true
	r, dir, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), opt)
	if err != nil || dir != "" || r.Verdict != report.Error {
		t.Fatalf("err %v dir %q verdict %s", err, dir, r.Verdict)
	}
	entries, _ := os.ReadDir(e.out)
	if len(entries) != 0 {
		t.Fatalf("dry-run wrote %d entries", len(entries))
	}
}

func TestRunSourceNamespaceUntouched(t *testing.T) {
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	r, _, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), e.opts())
	if err != nil {
		t.Fatal(err)
	}
	sb := r.SandboxNamespaces["orders"]
	if r.Verdict != report.Pass || sb == "" || e.exec.calls == 0 {
		t.Fatalf("drill did not run: verdict %s sandbox %q reasons %q", r.Verdict, sb, r.Reasons)
	}
	for _, a := range e.kube.Actions() {
		v := a.GetVerb()
		if v == "get" || v == "list" || v == "watch" {
			continue
		}
		ns := a.GetNamespace()
		if a.GetResource().Resource == "namespaces" {
			switch x := a.(type) {
			case clienttesting.CreateAction:
				ns = x.GetObject().(metav1.Object).GetName()
			case clienttesting.DeleteAction:
				ns = x.GetName()
			}
		}
		if ns != sb {
			t.Fatalf("write %s %s outside the sandbox (ns %q)", v, a.GetResource().Resource, ns)
		}
	}
	for _, a := range e.dyn.Actions() {
		v := a.GetVerb()
		if v == "get" || v == "list" {
			continue
		}
		if a.GetResource() != velero.RestoreGVR || a.GetNamespace() != "velero" {
			t.Fatalf("dynamic write %s %v in %s", v, a.GetResource(), a.GetNamespace())
		}
		if c, ok := a.(clienttesting.CreateAction); ok {
			u := c.GetObject().(*unstructured.Unstructured)
			if u.GetLabels()[sandbox.LabelRun] != r.RunID {
				t.Fatalf("restore not labelled with run: %v", u.GetLabels())
			}
		}
	}
	src, err := e.kube.CoreV1().Namespaces().Get(context.Background(), "orders", metav1.GetOptions{})
	if err != nil || src.UID != "orders-uid" || src.ResourceVersion != "7" {
		t.Fatalf("source namespace changed: %+v %v", src, err)
	}
	if _, err := e.kube.CoreV1().Pods("orders").Get(context.Background(), "db-0", metav1.GetOptions{}); err != nil {
		t.Fatalf("source pod gone: %v", err)
	}
}

func TestRunKeepSkipsCleanup(t *testing.T) {
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	d := loadDrill(t, "15m")
	d.Spec.Sandbox.Keep = true
	r, _, err := Run(context.Background(), d, e.deps(), e.opts())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.kube.CoreV1().Namespaces().Get(context.Background(), r.SandboxNamespaces["orders"], metav1.GetOptions{}); err != nil {
		t.Fatalf("kept sandbox missing: %v", err)
	}
	if len(r.Warnings) == 0 || !strings.Contains(strings.Join(r.Warnings, "\n"), "kept") {
		t.Fatalf("warnings %q", r.Warnings)
	}
}

func TestRunPushgateway(t *testing.T) {
	var got []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got, _ = io.ReadAll(req.Body)
	}))
	defer srv.Close()
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	opt := e.opts()
	opt.Pushgateway = srv.URL
	r, dir, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), opt)
	if err != nil || r.Verdict != report.Pass {
		t.Fatalf("err %v verdict %s %q", err, r.Verdict, r.Reasons)
	}
	if !bytes.Contains(got, []byte(`restorewitness_drill_success{drill="orders-db"} 1`)) {
		t.Fatalf("pushed body:\n%s", got)
	}
	prom, err := os.ReadFile(filepath.Join(dir, "metrics.prom"))
	if err != nil || !bytes.Equal(got, prom) {
		t.Fatalf("pushed metrics differ from signed metrics.prom (%v):\n%s\n---\n%s", err, got, prom)
	}

	opt.Pushgateway = "http://127.0.0.1:1"
	r, _, err = Run(context.Background(), loadDrill(t, "15m"), e.deps(), opt)
	if err != nil || r.Verdict != report.Pass || !strings.Contains(strings.Join(r.Warnings, "\n"), "pushgateway") {
		t.Fatalf("push failure must be a warning: err %v verdict %s warnings %q", err, r.Verdict, r.Warnings)
	}
}

func TestRunRequiresKey(t *testing.T) {
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	opt := e.opts()
	opt.Key = nil
	if _, _, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), opt); err == nil {
		t.Fatal("want error without a signing key")
	}
	if len(e.kube.Actions())+len(e.dyn.Actions()) != 0 {
		t.Fatal("no cluster call may happen before the key check")
	}
}

func hasWarning(r *report.Report, sub string) bool {
	return strings.Contains(strings.Join(r.Warnings, "\n"), sub)
}

func shortCleanupWait(t *testing.T, d time.Duration) {
	t.Helper()
	prev := cleanupWait
	cleanupWait = d
	t.Cleanup(func() { cleanupWait = prev })
}

// TestRunCleanupWaitsForTerminalRestore: Velero keeps restoring after a timeout, so sandboxes go only once the Restore is terminal.
func TestRunCleanupWaitsForTerminalRestore(t *testing.T) {
	e := newEnv(t, "InProgress", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	var created, completedAt, nsDeletedAt, restoreDeletedAt atomic.Value
	e.dyn.PrependReactor("create", "restores", func(clienttesting.Action) (bool, runtime.Object, error) {
		created.Store(time.Now())
		return false, nil, nil
	})
	e.dyn.PrependReactor("get", "restores", func(a clienttesting.Action) (bool, runtime.Object, error) {
		c, ok := created.Load().(time.Time)
		if !ok || time.Since(c) < 200*time.Millisecond {
			return false, nil, nil
		}
		g := a.(clienttesting.GetAction)
		obj, err := e.dyn.Tracker().Get(a.GetResource(), g.GetNamespace(), g.GetName())
		if err != nil {
			return true, nil, err
		}
		u := obj.(*unstructured.Unstructured).DeepCopy()
		_ = unstructured.SetNestedField(u.Object, "Completed", "status", "phase")
		if completedAt.Load() == nil {
			completedAt.Store(time.Now())
		}
		return true, u, nil
	})
	e.dyn.PrependReactor("delete", "restores", func(clienttesting.Action) (bool, runtime.Object, error) {
		restoreDeletedAt.Store(time.Now())
		return false, nil, nil
	})
	e.kube.PrependReactor("delete", "namespaces", func(clienttesting.Action) (bool, runtime.Object, error) {
		nsDeletedAt.Store(time.Now())
		return false, nil, nil
	})
	opt := e.opts()
	opt.Timeout = 50 * time.Millisecond
	r, dir, err := Run(context.Background(), loadDrill(t, "50ms"), e.deps(), opt)
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != report.Fail || !hasReason(r, "restore did not finish before timeout") {
		t.Fatalf("verdict %s reasons %q", r.Verdict, r.Reasons)
	}
	if hasWarning(r, "still running") {
		t.Fatalf("restore finished during cleanup wait, warnings %q", r.Warnings)
	}
	done, ok1 := completedAt.Load().(time.Time)
	nsDel, ok2 := nsDeletedAt.Load().(time.Time)
	rDel, ok3 := restoreDeletedAt.Load().(time.Time)
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("completed %v nsDeleted %v restoreDeleted %v", ok1, ok2, ok3)
	}
	if nsDel.Before(done) {
		t.Fatal("sandbox deleted while the Restore was still running")
	}
	if rDel.Before(nsDel) {
		t.Fatal("Restore must be deleted after the sandbox namespaces")
	}
	verifyBundle(t, dir, e.priv)
	assertCleaned(t, e)
}

func TestRunContextCancelErrorCleansUp(t *testing.T) {
	e := newEnv(t, "InProgress", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	shortCleanupWait(t, 50*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	r, dir, err := Run(ctx, loadDrill(t, "15m"), e.deps(), e.opts())
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != report.Error || !hasReason(r, "drill interrupted") {
		t.Fatalf("verdict %s reasons %q", r.Verdict, r.Reasons)
	}
	verifyBundle(t, dir, e.priv)
	assertCleaned(t, e)
}

func TestRunRestoreFailedCleansUp(t *testing.T) {
	e := newEnv(t, "Failed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	r, dir, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), e.opts())
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != report.Fail || !hasReason(r, "restore phase Failed") || r.Restore.Phase != "Failed" {
		t.Fatalf("verdict %s reasons %q restore %+v", r.Verdict, r.Reasons, r.Restore)
	}
	for _, c := range r.Checks {
		if c.Status != "skipped" {
			t.Fatalf("check %+v should be skipped", c)
		}
	}
	if e.exec.calls != 0 {
		t.Fatal("checks ran after a failed restore")
	}
	verifyBundle(t, dir, e.priv)
	assertCleaned(t, e)
}

func TestRunCreateRestoreErrorCleansSandbox(t *testing.T) {
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	e.dyn.PrependReactor("create", "restores", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("admission denied")
	})
	r, dir, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), e.opts())
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != report.Error || !hasReason(r, "admission denied") {
		t.Fatalf("verdict %s reasons %q", r.Verdict, r.Reasons)
	}
	if r.Restore.StartedAt != nil {
		t.Fatal("Restore.StartedAt must stay unset when the Restore was never created")
	}
	if hasWarning(r, "still running") {
		t.Fatalf("a Restore that does not exist is not running: %q", r.Warnings)
	}
	created := false
	for _, a := range e.kube.Actions() {
		if a.GetVerb() == "create" && a.GetResource().Resource == "namespaces" {
			created = true
		}
	}
	if !created {
		t.Fatal("test precondition: sandbox should have been created")
	}
	verifyBundle(t, dir, e.priv)
	assertCleaned(t, e)
}

// TestRunCreateRestoreRejectedNotTouched: a Restore whose create failed was never ours, so cleanup must not wait on or delete it.
func TestRunCreateRestoreRejectedNotTouched(t *testing.T) {
	gr := velero.RestoreGVR.GroupResource()
	for name, cerr := range map[string]error{
		"forbidden":     apierrors.NewForbidden(gr, "rw-x", fmt.Errorf("denied by policy")),
		"invalid":       apierrors.NewInvalid(schema.GroupKind{Group: "velero.io", Kind: "Restore"}, "rw-x", nil),
		"alreadyExists": apierrors.NewAlreadyExists(gr, "rw-x"),
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
			e.dyn.PrependReactor("create", "restores", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, cerr
			})
			r, _, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), e.opts())
			if err != nil {
				t.Fatal(err)
			}
			if r.Verdict != report.Error {
				t.Fatalf("verdict %s", r.Verdict)
			}
			if hasWarning(r, "still running") {
				t.Fatalf("false warning: %q", r.Warnings)
			}
			for _, a := range e.dyn.Actions() {
				if a.GetResource().Resource == "restores" && a.GetVerb() != "create" {
					t.Errorf("unexpected %s on restores", a.GetVerb())
				}
			}
			assertCleaned(t, e)
		})
	}
}

type httpForward struct{ addr string }

func (f httpForward) Forward(context.Context, string, string, int) (string, func(), error) {
	return f.addr, func() {}, nil
}

func TestRunHTTPCheckRecordsStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") }))
	defer srv.Close()
	d := loadDrill(t, "15m")
	d.Spec.Checks = append(d.Spec.Checks, config.Check{Name: "api", HTTP: &config.HTTP{
		Namespace: "orders", Selector: "app=db", Port: 80, Path: "/", Scheme: "http", Expect: config.HTTPExpect{Status: 200}}})
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	deps := e.deps()
	deps.Forward = httpForward{strings.TrimPrefix(srv.URL, "http://")}
	r, dir, err := Run(context.Background(), d, deps, e.opts())
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != report.Pass || len(r.Checks) != 3 {
		t.Fatalf("verdict %s reasons %q checks %+v", r.Verdict, r.Reasons, r.Checks)
	}
	c := r.Checks[2]
	if c.Type != "http" || c.HTTPStatus == nil || *c.HTTPStatus != 200 || c.Stdout != "ok" {
		t.Fatalf("http check %+v", c)
	}
	js, _ := os.ReadFile(filepath.Join(dir, "report.json"))
	if !bytes.Contains(js, []byte(`"httpStatus": 200`)) && !bytes.Contains(js, []byte(`"httpStatus":200`)) {
		t.Fatalf("report.json lacks httpStatus: %s", js)
	}
}

func TestNotifyURLNotLeaked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	const token = "/services/T000/B000/SECRETTOKEN"
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	e.exec.stdout = "999\n"
	var logs bytes.Buffer
	opt := e.opts()
	opt.Timeout = 100 * time.Millisecond
	opt.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	opt.Notify = notify.Config{Slack: srv.URL + token, Webhook: "http://127.0.0.1:1" + token, On: "fail"}
	r, dir, err := Run(context.Background(), loadDrill(t, "50ms"), e.deps(), opt)
	if err != nil || r.Verdict != report.Fail {
		t.Fatalf("err %v verdict %s", err, r.Verdict)
	}
	if !strings.Contains(logs.String(), "notify") || !strings.Contains(logs.String(), strings.TrimPrefix(srv.URL, "http://")) {
		t.Fatalf("failure should be logged with the host:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), "SECRETTOKEN") || strings.Contains(logs.String(), "/services") {
		t.Errorf("log leaks the URL:\n%s", logs.String())
	}
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		b, _ := os.ReadFile(filepath.Join(dir, f.Name()))
		if bytes.Contains(b, []byte("SECRETTOKEN")) || bytes.Contains(b, []byte(srv.URL)) {
			t.Errorf("%s leaks the URL", f.Name())
		}
	}
	verifyBundle(t, dir, e.priv)
}

func TestNotifySentAfterBundleAndSkippedOnDryRun(t *testing.T) {
	var n atomic.Int32
	var bundle atomic.Value
	var dirSeen atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n.Add(1)
		b, _ := io.ReadAll(req.Body)
		var p struct{ Bundle string }
		_ = json.Unmarshal(b, &p)
		bundle.Store(p.Bundle)
		_, err := os.Stat(filepath.Join(p.Bundle, "manifest.sig"))
		dirSeen.Store(err == nil)
	}))
	defer srv.Close()
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	e.exec.stdout = "999\n"
	opt := e.opts()
	opt.Timeout = 100 * time.Millisecond
	opt.Notify = notify.Config{Webhook: srv.URL, On: "fail"}
	_, dir, _ := Run(context.Background(), loadDrill(t, "50ms"), e.deps(), opt)
	if n.Load() != 1 || bundle.Load() != dir || !dirSeen.Load() {
		t.Fatalf("calls %d bundle %v want %s signed %v", n.Load(), bundle.Load(), dir, dirSeen.Load())
	}

	// ERROR verdict (missing backup) also notifies when On is fail
	e2 := newEnv(t, "Completed")
	opt = e2.opts()
	opt.Notify = notify.Config{Webhook: srv.URL, On: "fail"}
	if r, _, _ := Run(context.Background(), loadDrill(t, "15m"), e2.deps(), opt); r.Verdict != report.Error {
		t.Fatalf("verdict %s", r.Verdict)
	}
	if n.Load() != 2 {
		t.Fatalf("ERROR should notify, calls %d", n.Load())
	}

	opt.DryRun = true
	opt.Notify.On = "always"
	Run(context.Background(), loadDrill(t, "15m"), e.deps(), opt)
	if n.Load() != 2 {
		t.Fatalf("dry-run must never notify, calls %d", n.Load())
	}
}

func TestNotifyOnBundleWriteError(t *testing.T) {
	var bodies []map[string]any
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var p map[string]any
		_ = json.NewDecoder(req.Body).Decode(&p)
		mu.Lock()
		bodies = append(bodies, p)
		mu.Unlock()
	}))
	defer srv.Close()
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	opt := e.opts()
	opt.Out = filepath.Join(blocker, "runs")
	opt.Notify = notify.Config{Webhook: srv.URL, On: "fail"}
	r, dir, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), opt)
	if err == nil || dir != "" || r.Verdict != report.Error || !hasReason(r, "write bundle: ") {
		t.Fatalf("err %v dir %q verdict %s reasons %v", err, dir, r.Verdict, r.Reasons)
	}
	if len(bodies) != 1 || bodies[0]["verdict"] != "ERROR" || bodies[0]["bundle"] != "" {
		t.Fatalf("notifications %v", bodies)
	}
}

func TestPushErrorVerdictOnBundleWriteError(t *testing.T) {
	var mu sync.Mutex
	var last []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		mu.Lock()
		last = b
		mu.Unlock()
	}))
	defer srv.Close()
	e := newEnv(t, "Completed", backupObj("nightly-1", time.Now().Add(-time.Hour)))
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	opt := e.opts()
	opt.Out = filepath.Join(blocker, "runs")
	opt.Pushgateway = srv.URL
	r, _, err := Run(context.Background(), loadDrill(t, "15m"), e.deps(), opt)
	if err == nil || r.Verdict != report.Error {
		t.Fatalf("err %v verdict %s", err, r.Verdict)
	}
	for _, want := range []string{`restorewitness_drill_success{drill="orders-db"} 0`, `restorewitness_drill_verdict{drill="orders-db",verdict="ERROR"} 1`} {
		if !bytes.Contains(last, []byte(want)) {
			t.Errorf("last push lacks %s:\n%s", want, last)
		}
	}
}
