package sandbox

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/SaiPisey2/restorewitness/internal/velero"
)

func ns(name string, labels map[string]string, created time.Time) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels, CreationTimestamp: metav1.NewTime(created)}}
}

func TestRunIDFormat(t *testing.T) {
	re := regexp.MustCompile(`^[a-z0-9]{6}$`)
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		id := NewRunID()
		if !re.MatchString(id) {
			t.Fatalf("bad run id %q", id)
		}
		seen[id] = true
	}
	if len(seen) < 2 {
		t.Fatal("run ids not random")
	}
}

func TestNamesBasic(t *testing.T) {
	m, err := Names("rw-", []string{"shop", "db"}, "abc123")
	if err != nil {
		t.Fatal(err)
	}
	if m["shop"] != "rw-shop-abc123" || m["db"] != "rw-db-abc123" {
		t.Fatalf("got %v", m)
	}
}

func TestNamesTruncatesLongSource(t *testing.T) {
	src := strings.Repeat("a", 40) + "-" + strings.Repeat("b", 30)
	m, err := Names("rw-", []string{src}, "abc123")
	if err != nil {
		t.Fatal(err)
	}
	got := m[src]
	if len(got) > 63 || !strings.HasPrefix(got, "rw-") || !strings.HasSuffix(got, "-abc123") {
		t.Fatalf("bad name %q (%d)", got, len(got))
	}
	if strings.Contains(got, "--") {
		t.Fatalf("trailing dash not trimmed: %q", got)
	}
	// source part ends exactly on a dash boundary
	src2 := strings.Repeat("a", 63-len("rw-")-len("-abc123")-1) + "-zzzz"
	m, err = Names("rw-", []string{src2}, "abc123")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(m[src2], "--") || len(m[src2]) > 63 {
		t.Fatalf("bad %q", m[src2])
	}
}

func TestNamesCollision(t *testing.T) {
	a := strings.Repeat("a", 60) + "x"
	b := strings.Repeat("a", 60) + "y"
	if _, err := Names("rw-", []string{a, b}, "abc123"); err == nil {
		t.Fatal("expected collision error")
	}
	if _, err := Names("rw-", []string{"shop", "shop"}, "abc123"); err == nil {
		t.Fatal("expected duplicate error")
	}
}

func TestNamesInvalid(t *testing.T) {
	if _, err := Names("RW_", []string{"shop"}, "abc123"); err == nil {
		t.Fatal("expected DNS error")
	}
}

func TestGateRejectsExisting(t *testing.T) {
	k := fake.NewSimpleClientset(ns("rw-shop-abc123", nil, time.Now()))
	err := Gate(context.Background(), k, "rw-", map[string]string{"shop": "rw-shop-abc123"})
	if err == nil {
		t.Fatal("expected exists error")
	}
	if err := Gate(context.Background(), fake.NewSimpleClientset(), "rw-", map[string]string{"shop": "rw-shop-abc123"}); err != nil {
		t.Fatal(err)
	}
}

func TestGateRejectsSourceEqual(t *testing.T) {
	k := fake.NewSimpleClientset()
	if err := Gate(context.Background(), k, "rw-", map[string]string{"rw-shop": "rw-shop"}); err == nil {
		t.Fatal("expected source==target error")
	}
	// target equals another source
	if err := Gate(context.Background(), k, "rw-", map[string]string{"rw-a": "rw-b", "rw-b": "rw-c"}); err == nil {
		t.Fatal("expected target==other source error")
	}
	if err := Gate(context.Background(), k, "rw-", map[string]string{"shop": "prod"}); err == nil {
		t.Fatal("expected missing prefix error")
	}
}

func TestCreateLabelsAndPolicy(t *testing.T) {
	k := fake.NewSimpleClientset()
	m := map[string]string{"shop": "rw-shop-abc123"}
	if err := Create(context.Background(), k, m, "nightly", "abc123", true); err != nil {
		t.Fatal(err)
	}
	n, err := k.CoreV1().Namespaces().Get(context.Background(), "rw-shop-abc123", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if n.Labels[LabelSandbox] != "true" || n.Labels[LabelRun] != "abc123" || n.Labels[LabelDrill] != "nightly" {
		t.Fatalf("labels %v", n.Labels)
	}
	np, err := k.NetworkingV1().NetworkPolicies("rw-shop-abc123").Get(context.Background(), "rw-deny-all", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(np.Spec.PodSelector.MatchLabels) != 0 || len(np.Spec.PodSelector.MatchExpressions) != 0 ||
		len(np.Spec.Ingress) != 0 || len(np.Spec.Egress) != 0 || len(np.Spec.PolicyTypes) != 2 ||
		np.Spec.PolicyTypes[0] != networkingv1.PolicyTypeIngress || np.Spec.PolicyTypes[1] != networkingv1.PolicyTypeEgress {
		t.Fatalf("bad policy %+v", np.Spec)
	}

	k2 := fake.NewSimpleClientset()
	if err := Create(context.Background(), k2, m, "nightly", "abc123", false); err != nil {
		t.Fatal(err)
	}
	l, _ := k2.NetworkingV1().NetworkPolicies("").List(context.Background(), metav1.ListOptions{})
	if len(l.Items) != 0 {
		t.Fatal("policy created with denyAll=false")
	}
}

func TestCleanupOnlyOwn(t *testing.T) {
	now := time.Now()
	own := map[string]string{LabelSandbox: "true", LabelRun: "abc123"}
	other := map[string]string{LabelSandbox: "true", LabelRun: "zzz999"}
	k := fake.NewSimpleClientset(
		ns("own", own, now), ns("other", other, now),
		ns("unlabelled", nil, now), ns("nosandbox", map[string]string{LabelRun: "abc123"}, now),
	)
	m := map[string]string{"a": "own", "b": "other", "c": "unlabelled", "d": "nosandbox", "e": "gone"}
	errs := Cleanup(context.Background(), k, m, "abc123")
	if len(errs) != 3 {
		t.Fatalf("want 3 refusals, got %v", errs)
	}
	for _, e := range errs {
		if !strings.Contains(e.Error(), "refusing to delete") || !strings.Contains(e.Error(), "not a sandbox of run abc123") {
			t.Fatalf("bad err %v", e)
		}
	}
	list, _ := k.CoreV1().Namespaces().List(context.Background(), metav1.ListOptions{})
	got := map[string]bool{}
	for _, n := range list.Items {
		got[n.Name] = true
	}
	if got["own"] || !got["other"] || !got["unlabelled"] || !got["nosandbox"] {
		t.Fatalf("remaining %v", got)
	}
	// empty runID must never match
	k2 := fake.NewSimpleClientset(ns("x", map[string]string{LabelSandbox: "true"}, now))
	if errs := Cleanup(context.Background(), k2, map[string]string{"a": "x"}, ""); len(errs) != 1 {
		t.Fatalf("empty run id must refuse: %v", errs)
	}
}

func restore(name, nsName string, labels map[string]string, created time.Time) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "velero.io/v1", "kind": "Restore", "metadata": map[string]any{"name": name, "namespace": nsName}}}
	u.SetLabels(labels)
	u.SetCreationTimestamp(metav1.NewTime(created))
	return u
}

func dynWith(objs ...runtime.Object) *dynfake.FakeDynamicClient {
	return dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{velero.RestoreGVR: "RestoreList"}, objs...)
}

func sweepFixture() (*fake.Clientset, *dynfake.FakeDynamicClient, time.Time) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-10 * time.Hour)
	young := now.Add(-1 * time.Hour)
	sb := func(r string) map[string]string { return map[string]string{LabelSandbox: "true", LabelRun: r} }
	k := fake.NewSimpleClientset(
		ns("old", sb("r1"), old),
		ns("young", sb("r2"), young),
		ns("unlabelled", nil, old),
		ns("norun", map[string]string{LabelSandbox: "true"}, old),
		ns("emptyrun", map[string]string{LabelSandbox: "true", LabelRun: ""}, old),
		ns("onlyrun", map[string]string{LabelRun: "r1"}, old),
	)
	d := dynWith(
		restore("rold", "velero", sb("r1"), old),
		restore("ryoung", "velero", sb("r2"), young),
		restore("rplain", "velero", nil, old),
		restore("rnorun", "velero", map[string]string{LabelSandbox: "true"}, old),
		restore("rother", "other", sb("r1"), old),
	)
	return k, d, now
}

func TestSweepAgeAndLabels(t *testing.T) {
	k, d, now := sweepFixture()
	res, err := Sweep(context.Background(), k, d, "velero", 6*time.Hour, now, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Namespaces) != 1 || res.Namespaces[0] != "old" {
		t.Fatalf("namespaces %v", res.Namespaces)
	}
	if len(res.Restores) != 1 || res.Restores[0] != "rold" {
		t.Fatalf("restores %v", res.Restores)
	}
	list, _ := k.CoreV1().Namespaces().List(context.Background(), metav1.ListOptions{})
	if len(list.Items) != 5 {
		t.Fatalf("expected 5 survivors, got %d", len(list.Items))
	}
	rl, _ := d.Resource(velero.RestoreGVR).Namespace("velero").List(context.Background(), metav1.ListOptions{})
	if len(rl.Items) != 3 {
		t.Fatalf("expected 3 velero restores left, got %d", len(rl.Items))
	}
	if _, err := d.Resource(velero.RestoreGVR).Namespace("other").Get(context.Background(), "rother", metav1.GetOptions{}); err != nil {
		t.Fatal("restore outside velero ns touched")
	}
}

func TestSweepDryRun(t *testing.T) {
	k, d, now := sweepFixture()
	res, err := Sweep(context.Background(), k, d, "velero", 6*time.Hour, now, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Namespaces) != 1 || len(res.Restores) != 1 {
		t.Fatalf("result %+v", res)
	}
	list, _ := k.CoreV1().Namespaces().List(context.Background(), metav1.ListOptions{})
	if len(list.Items) != 6 {
		t.Fatal("dry run deleted namespaces")
	}
	rl, _ := d.Resource(velero.RestoreGVR).Namespace("velero").List(context.Background(), metav1.ListOptions{})
	if len(rl.Items) != 4 {
		t.Fatal("dry run deleted restores")
	}
}
