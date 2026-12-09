package checks

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/SaiPisey2/restorewitness/internal/config"
)

type fakeExec struct {
	stdout, stderr string
	code           int
	err            error
	gotNS, gotPod  string
	calls          int
}

func (f *fakeExec) Exec(_ context.Context, ns, pod, _ string, _ []string) ([]byte, []byte, int, error) {
	f.calls++
	f.gotNS, f.gotPod = ns, pod
	return []byte(f.stdout), []byte(f.stderr), f.code, f.err
}

func pod(ns, name string, ready bool, labels map[string]string) *corev1.Pod {
	st := corev1.ConditionFalse
	if ready {
		st = corev1.ConditionTrue
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels},
		Status:     corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: st}}},
	}
}

var app = map[string]string{"app": "db"}

func newEnv(ex Executor, objs ...runtime.Object) Env {
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	scheme := runtime.NewScheme()
	return Env{
		Kube:    kfake.NewSimpleClientset(objs...),
		Dynamic: dynfake.NewSimpleDynamicClient(scheme),
		Mapper:  mapper,
		Exec:    ex,
		Mapping: map[string]string{"prod": "rw-prod"},
	}
}

func podsCheck(min int) config.Check {
	return config.Check{Name: "p", PodsReady: &config.PodsReady{Namespace: "prod", Selector: "app=db", Min: min}}
}

func TestPodsReadyCounts(t *testing.T) {
	env := newEnv(nil,
		pod("rw-prod", "a", true, app), pod("rw-prod", "b", true, app), pod("rw-prod", "c", false, app))
	r := Run(context.Background(), env, podsCheck(3))
	if r.Status != StatusFail || r.Message != "2 ready pods, want at least 3" {
		t.Fatalf("got %+v", r)
	}
	if r := Run(context.Background(), env, podsCheck(2)); r.Status != StatusPass {
		t.Fatalf("got %+v", r)
	}
}

func TestPodsReadyUsesSandboxNamespace(t *testing.T) {
	env := newEnv(nil, pod("prod", "a", true, app))
	if r := Run(context.Background(), env, podsCheck(1)); r.Status != StatusFail {
		t.Fatalf("source ns pod must not count: %+v", r)
	}
	c := podsCheck(1)
	c.PodsReady.Namespace = "unmapped"
	if r := Run(context.Background(), env, c); r.Status != StatusError {
		t.Fatalf("unmapped ns must error: %+v", r)
	}
}

func cm(ns, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("v1")
	u.SetKind("ConfigMap")
	u.SetNamespace(ns)
	u.SetName(name)
	return u
}

func resCheck(kind string) config.Check {
	return config.Check{Name: "r", ResourceExists: &config.ResourceExists{Namespace: "prod", APIVersion: "v1", Kind: kind, Name: "cfg"}}
}

func TestResourceExistsFound(t *testing.T) {
	env := newEnv(nil)
	env.Dynamic = dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{{Version: "v1", Resource: "configmaps"}: "ConfigMapList"}, cm("rw-prod", "cfg"))
	if r := Run(context.Background(), env, resCheck("ConfigMap")); r.Status != StatusPass {
		t.Fatalf("got %+v", r)
	}
}

func TestResourceExistsMissing(t *testing.T) {
	env := newEnv(nil)
	if r := Run(context.Background(), env, resCheck("ConfigMap")); r.Status != StatusFail {
		t.Fatalf("got %+v", r)
	}
	if r := Run(context.Background(), env, resCheck("Nope")); r.Status != StatusError {
		t.Fatalf("mapping failure must error: %+v", r)
	}
}

func execCheck(code int, re string, redact bool) config.Check {
	return config.Check{Name: "e", Exec: &config.Exec{
		Namespace: "prod", Selector: "app=db", Command: []string{"x"},
		Expect: config.ExecExpect{ExitCode: code, StdoutRegex: re}, Redact: redact}}
}

func readyEnv(ex Executor) Env {
	return newEnv(ex, pod("rw-prod", "b", true, app), pod("rw-prod", "a", true, app), pod("rw-prod", "c", false, app))
}

func TestExecPass(t *testing.T) {
	f := &fakeExec{stdout: "count=42\n"}
	r := Run(context.Background(), readyEnv(f), execCheck(0, `count=\d+`, false))
	if r.Status != StatusPass || r.Stdout != "count=42\n" || r.ExitCode == nil || *r.ExitCode != 0 {
		t.Fatalf("got %+v", r)
	}
	if f.gotNS != "rw-prod" || f.gotPod != "a" {
		t.Fatalf("ns=%s pod=%s", f.gotNS, f.gotPod)
	}
}

func TestExecWrongExitCode(t *testing.T) {
	r := Run(context.Background(), readyEnv(&fakeExec{code: 2}), execCheck(0, "", false))
	if r.Status != StatusFail || !strings.Contains(r.Message, "exit code 2") {
		t.Fatalf("got %+v", r)
	}
}

func TestExecRegexMismatch(t *testing.T) {
	r := Run(context.Background(), readyEnv(&fakeExec{stdout: "nope"}), execCheck(0, `^\d+$`, false))
	if r.Status != StatusFail || !strings.Contains(r.Message, "does not match") {
		t.Fatalf("got %+v", r)
	}
}

func TestExecNoReadyPod(t *testing.T) {
	env := newEnv(&fakeExec{}, pod("rw-prod", "c", false, app))
	r := Run(context.Background(), env, execCheck(0, "", false))
	if r.Status != StatusFail || r.Message != "no ready pod for selector app=db" {
		t.Fatalf("got %+v", r)
	}
}

func TestExecTruncatesOutput(t *testing.T) {
	r := Run(context.Background(), readyEnv(&fakeExec{stdout: strings.Repeat("x", 5000), stderr: strings.Repeat("y", 5000)}), execCheck(0, "", false))
	if r.Status != StatusPass {
		t.Fatalf("got %+v", r)
	}
	want := strings.Repeat("x", 4096) + "…[truncated]"
	if r.Stdout != want || !strings.HasPrefix(r.Stderr, strings.Repeat("y", 4096)) || !strings.HasSuffix(r.Stderr, "…[truncated]") {
		t.Fatalf("stdout len %d stderr len %d", len(r.Stdout), len(r.Stderr))
	}
}

func TestExecRedact(t *testing.T) {
	r := Run(context.Background(), readyEnv(&fakeExec{stdout: "secret", stderr: "err"}), execCheck(0, "secret", true))
	const sum = "2bb80d537b1da3e38bd30361aa855686bde0eacd7162fef6a25fe97bf527a25b"
	if r.Status != StatusPass || r.Stdout != "" || r.Stderr != "" || r.StdoutSHA256 != sum {
		t.Fatalf("got %+v", r)
	}
}

func TestRunWithRetryEventuallyPasses(t *testing.T) {
	env := newEnv(nil)
	n := 0
	env.Exec = nil
	c := podsCheck(1)
	// create the pod on the third attempt via a reactor-free approach: wrap Kube calls by counting Run calls
	cs := env.Kube.(*kfake.Clientset)
	cs.PrependReactor("list", "pods", func(a clienttesting.Action) (bool, runtime.Object, error) {
		n++
		l := &corev1.PodList{}
		if n >= 3 {
			l.Items = []corev1.Pod{*pod("rw-prod", "a", true, app)}
		}
		return true, l, nil
	})
	r, attempts := RunWithRetry(context.Background(), env, c, time.Now().Add(5*time.Second), time.Millisecond)
	if r.Status != StatusPass || attempts != 3 {
		t.Fatalf("got %+v attempts=%d", r, attempts)
	}
}

func TestRunWithRetryDeadline(t *testing.T) {
	env := newEnv(nil)
	start := time.Now()
	r, attempts := RunWithRetry(context.Background(), env, podsCheck(1), time.Now().Add(50*time.Millisecond), 10*time.Millisecond)
	if r.Status != StatusFail || attempts < 1 || time.Since(start) > 2*time.Second {
		t.Fatalf("got %+v attempts=%d", r, attempts)
	}
}
