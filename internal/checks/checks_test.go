package checks

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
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
)

type fakeExec struct {
	stdout, stderr string
	code           int
	err            error
	gotNS, gotPod  string
	gotContainer   string
	calls          int
}

func (f *fakeExec) Exec(_ context.Context, ns, pod, container string, _ []string) ([]byte, []byte, int, error) {
	f.calls++
	f.gotNS, f.gotPod, f.gotContainer = ns, pod, container
	return []byte(f.stdout), []byte(f.stderr), f.code, f.err
}

func pod(ns, name string, ready bool, labels map[string]string) *corev1.Pod {
	st := corev1.ConditionFalse
	if ready {
		st = corev1.ConditionTrue
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "db"}}},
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

func TestExecDefaultsContainerOnMultiContainerPod(t *testing.T) {
	multi := func(annotations map[string]string) *corev1.Pod {
		p := pod("rw-prod", "a", true, app)
		p.Annotations = annotations
		p.Spec.InitContainers = []corev1.Container{{Name: "restore-wait"}}
		p.Spec.Containers = []corev1.Container{{Name: "db"}, {Name: "web"}}
		return p
	}
	for _, tc := range []struct {
		name, set, want string
		ann             map[string]string
	}{
		{"first container", "", "db", nil},
		{"default-container annotation", "", "web", map[string]string{"kubectl.kubernetes.io/default-container": "web"}},
		{"annotation naming no container", "", "db", map[string]string{"kubectl.kubernetes.io/default-container": "gone"}},
		{"explicit container wins", "web", "web", map[string]string{"kubectl.kubernetes.io/default-container": "db"}},
	} {
		f := &fakeExec{}
		c := execCheck(0, "", false)
		c.Exec.Container = tc.set
		r := Run(context.Background(), newEnv(f, multi(tc.ann)), c)
		if r.Status != StatusPass || f.gotContainer != tc.want || r.Message != "exit 0 (container "+tc.want+")" {
			t.Errorf("%s: container %q, want %q (%+v)", tc.name, f.gotContainer, tc.want, r)
		}
	}
}

func TestExecWrongExitCode(t *testing.T) {
	r := Run(context.Background(), readyEnv(&fakeExec{code: 2}), execCheck(0, "", false))
	if r.Status != StatusFail || !strings.HasSuffix(r.Message, "exit code 2, want 0 (container db)") {
		t.Fatalf("got %+v", r)
	}
}

func TestExecMessageNamesContainer(t *testing.T) {
	r := Run(context.Background(), readyEnv(&fakeExec{stdout: "42\n"}), execCheck(0, `^\d+\s*$`, true))
	if r.Status != StatusPass || r.Message != "exit 0, output matched (container db)" {
		t.Fatalf("got %+v", r)
	}
	r = Run(context.Background(), readyEnv(&fakeExec{stdout: "nope"}), execCheck(0, `^\d+$`, false))
	if !strings.HasSuffix(r.Message, "(container db)") {
		t.Fatalf("fail message %q lacks the container", r.Message)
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

// fakeForward hands out a local address (an httptest server's by default) and counts closes.
type fakeForward struct {
	addr          string
	err           error
	calls, closes int
	gotNS, gotPod string
	gotPort       int
}

func (f *fakeForward) Forward(_ context.Context, ns, pod string, port int) (string, func(), error) {
	f.calls++
	f.gotNS, f.gotPod, f.gotPort = ns, pod, port
	if f.err != nil {
		return "", nil, f.err
	}
	return f.addr, func() { f.closes++ }, nil
}

func serverForward(srv *httptest.Server) *fakeForward {
	return &fakeForward{addr: strings.TrimPrefix(strings.TrimPrefix(srv.URL, "http://"), "https://")}
}

func httpEnv(f Forwarder) Env {
	env := readyEnv(nil)
	env.Forward = f
	return env
}

func httpCheck(status int, re string, redact bool) config.Check {
	return config.Check{Name: "h", HTTP: &config.HTTP{
		Namespace: "prod", Selector: "app=db", Port: 8080, Path: "/healthz", Scheme: "http",
		Expect: config.HTTPExpect{Status: status, BodyRegex: re}, Redact: redact}}
}

func okServer(body string, code int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" || r.Method != http.MethodGet {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.WriteHeader(code)
		fmt.Fprint(w, body)
	}))
}

func TestHTTPPass(t *testing.T) {
	srv := okServer("ok build=7", 200)
	defer srv.Close()
	f := serverForward(srv)
	r := Run(context.Background(), httpEnv(f), httpCheck(200, `build=\d+`, false))
	if r.Status != StatusPass || r.Stdout != "ok build=7" || r.HTTPStatus == nil || *r.HTTPStatus != 200 || r.StdoutSHA256 == "" {
		t.Fatalf("got %+v", r)
	}
	if f.gotNS != "rw-prod" || f.gotPod != "a" || f.gotPort != 8080 {
		t.Fatalf("forwarded to %s/%s:%d", f.gotNS, f.gotPod, f.gotPort)
	}
}

func TestHTTPStatusMismatch(t *testing.T) {
	srv := okServer("boom", 500)
	defer srv.Close()
	r := Run(context.Background(), httpEnv(serverForward(srv)), httpCheck(200, "", false))
	if r.Status != StatusFail || !strings.Contains(r.Message, "status 500, want 200") || r.HTTPStatus == nil || *r.HTTPStatus != 500 {
		t.Fatalf("got %+v", r)
	}
}

func TestHTTPBodyRegexMismatch(t *testing.T) {
	srv := okServer("nope", 200)
	defer srv.Close()
	r := Run(context.Background(), httpEnv(serverForward(srv)), httpCheck(200, `^\d+$`, false))
	if r.Status != StatusFail || !strings.Contains(r.Message, "body does not match") || r.HTTPStatus == nil || *r.HTTPStatus != 200 {
		t.Fatalf("got %+v", r)
	}
}

func TestHTTPNoReadyPod(t *testing.T) {
	f := &fakeForward{addr: "127.0.0.1:1"}
	env := newEnv(nil, pod("rw-prod", "c", false, app))
	env.Forward = f
	r := Run(context.Background(), env, httpCheck(200, "", false))
	if r.Status != StatusFail || r.Message != "no ready pod for selector app=db" || f.calls != 0 {
		t.Fatalf("got %+v calls=%d", r, f.calls)
	}
}

// closedAddr returns a loopback address nothing listens on.
func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := l.Addr().String()
	l.Close()
	return a
}

func TestHTTPConnRefusedFails(t *testing.T) {
	f := &fakeForward{addr: closedAddr(t)}
	r := Run(context.Background(), httpEnv(f), httpCheck(200, "", false))
	if r.Status != StatusFail || r.HTTPStatus != nil || !strings.Contains(r.Message, "connect") {
		t.Fatalf("got %+v", r)
	}
	if f.closes != 1 {
		t.Fatalf("closes = %d", f.closes)
	}
}

func TestHTTPForwarderClosed(t *testing.T) {
	cases := []struct {
		name string
		body string
		code int
		chk  config.Check
		conn bool
	}{
		{"pass", "ok", 200, httpCheck(200, "ok", false), true},
		{"status mismatch", "ok", 503, httpCheck(200, "", false), true},
		{"regex mismatch", "ok", 200, httpCheck(200, "zzz", false), true},
		{"refused", "", 0, httpCheck(200, "", false), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeForward{addr: closedAddr(t)}
			if c.conn {
				srv := okServer(c.body, c.code)
				defer srv.Close()
				f = serverForward(srv)
			}
			Run(context.Background(), httpEnv(f), c.chk)
			if f.calls != 1 || f.closes != 1 {
				t.Fatalf("calls=%d closes=%d", f.calls, f.closes)
			}
		})
	}
}

func TestHTTPRedact(t *testing.T) {
	srv := okServer("secret", 200)
	defer srv.Close()
	r := Run(context.Background(), httpEnv(serverForward(srv)), httpCheck(200, "secret", true))
	const sum = "2bb80d537b1da3e38bd30361aa855686bde0eacd7162fef6a25fe97bf527a25b"
	if r.Status != StatusPass || r.Stdout != "" || r.StdoutSHA256 != sum || r.HTTPStatus == nil {
		t.Fatalf("got %+v", r)
	}
}

func TestHTTPTruncatesBody(t *testing.T) {
	srv := okServer(strings.Repeat("x", 5000), 200)
	defer srv.Close()
	r := Run(context.Background(), httpEnv(serverForward(srv)), httpCheck(200, "", false))
	if r.Status != StatusPass || r.Stdout != strings.Repeat("x", 4096)+"…[truncated]" {
		t.Fatalf("status %s stdout len %d", r.Status, len(r.Stdout))
	}
}

func TestHTTPUsesSandboxNamespace(t *testing.T) {
	f := &fakeForward{addr: "127.0.0.1:1"}
	env := newEnv(nil, pod("prod", "a", true, app))
	env.Forward = f
	if r := Run(context.Background(), env, httpCheck(200, "", false)); r.Status != StatusFail || f.calls != 0 {
		t.Fatalf("source ns pod must not count: %+v calls=%d", r, f.calls)
	}
	c := httpCheck(200, "", false)
	c.HTTP.Namespace = "unmapped"
	if r := Run(context.Background(), env, c); r.Status != StatusError || f.calls != 0 {
		t.Fatalf("unmapped ns must error: %+v", r)
	}
}

func TestHTTPRedirectNotFollowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	r := Run(context.Background(), httpEnv(serverForward(srv)), httpCheck(302, "", false))
	if r.Status != StatusPass || *r.HTTPStatus != 302 {
		t.Fatalf("got %+v", r)
	}
	if r := Run(context.Background(), httpEnv(serverForward(srv)), httpCheck(200, "", false)); r.Status != StatusFail {
		t.Fatalf("redirect must not be followed: %+v", r)
	}
}

func TestHTTPSSkipsVerify(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "secure") }))
	defer srv.Close()
	c := httpCheck(200, "secure", false)
	c.HTTP.Scheme = "https"
	if r := Run(context.Background(), httpEnv(serverForward(srv)), c); r.Status != StatusPass {
		t.Fatalf("got %+v", r)
	}
}

func TestHTTPErrorClasses(t *testing.T) {
	forbidden := apierrors.NewForbidden(corev1.Resource("pods/portforward"), "a", errors.New("denied"))
	invalid := apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("Pod").GroupKind(), "a", nil)
	rows := []struct {
		name string
		env  func() Env
		want Status
	}{
		{"nil forwarder", func() Env { return httpEnv(nil) }, StatusError},
		{"forbidden", func() Env { return httpEnv(&fakeForward{err: forbidden}) }, StatusError},
		{"setup error", func() Env { return httpEnv(&fakeForward{err: &forwardSetupError{errors.New("no transport")}}) }, StatusError},
		{"dial failure", func() Env { return httpEnv(&fakeForward{err: errors.New("lost connection to pod")}) }, StatusFail},
		{"invalid", func() Env { return httpEnv(&fakeForward{err: invalid}) }, StatusError},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			if got := Run(context.Background(), r.env(), httpCheck(200, "", false)); got.Status != r.want {
				t.Fatalf("got %+v, want %s", got, r.want)
			}
		})
	}
}
