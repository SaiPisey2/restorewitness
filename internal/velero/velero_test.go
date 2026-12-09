package velero

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/config"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynfake "k8s.io/client-go/dynamic/fake"
)

func backupObj(name, phase, completed string, labels map[string]string, nss ...string) *unstructured.Unstructured {
	inc := make([]any, len(nss))
	for i, n := range nss {
		inc[i] = n
	}
	status := map[string]any{"phase": phase}
	if completed != "" {
		status["completionTimestamp"] = completed
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "velero.io/v1",
		"kind":       "Backup",
		"metadata":   map[string]any{"name": name, "namespace": "velero"},
		"spec":       map[string]any{"includedNamespaces": inc},
		"status":     status,
	}}
	if labels != nil {
		u.SetLabels(labels)
	}
	return u
}

func newFake(objs ...runtime.Object) dynamic.Interface {
	return dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{BackupGVR: "BackupList", RestoreGVR: "RestoreList"}, objs...)
}

func TestResolveByName(t *testing.T) {
	dyn := newFake(backupObj("b1", "Completed", "2026-01-02T03:04:05Z", nil, "app"))
	b, err := ResolveBackup(context.Background(), dyn, "velero", config.BackupRef{Name: "b1"})
	if err != nil {
		t.Fatal(err)
	}
	if b.Name != "b1" || b.Phase != "Completed" || b.Completion.Year() != 2026 || len(b.IncludedNamespaces) != 1 {
		t.Fatalf("unexpected backup: %+v", b)
	}
}

func TestResolveByNameNotCompleted(t *testing.T) {
	dyn := newFake(backupObj("b1", "PartiallyFailed", "2026-01-02T03:04:05Z", nil))
	_, err := ResolveBackup(context.Background(), dyn, "velero", config.BackupRef{Name: "b1"})
	if err == nil || err.Error() != "backup b1 phase is PartiallyFailed, want Completed" {
		t.Fatalf("got %v", err)
	}
}

func TestResolveLatestFromSchedule(t *testing.T) {
	l := map[string]string{"velero.io/schedule-name": "daily"}
	dyn := newFake(
		backupObj("old", "Completed", "2026-01-01T00:00:00Z", l),
		backupObj("new", "Completed", "2026-01-03T00:00:00Z", l),
		backupObj("newest-failed", "Failed", "2026-01-04T00:00:00Z", l),
		backupObj("other", "Completed", "2026-01-05T00:00:00Z", map[string]string{"velero.io/schedule-name": "hourly"}),
	)
	b, err := ResolveBackup(context.Background(), dyn, "velero", config.BackupRef{LatestFrom: &config.LatestFrom{Schedule: "daily"}})
	if err != nil {
		t.Fatal(err)
	}
	if b.Name != "new" {
		t.Fatalf("got %s", b.Name)
	}
}

func TestResolveLatestFromNamespace(t *testing.T) {
	dyn := newFake(
		backupObj("a", "Completed", "2026-01-01T00:00:00Z", nil, "app"),
		backupObj("b", "Completed", "2026-01-02T00:00:00Z", nil, "other"),
		backupObj("c", "Completed", "2026-01-03T00:00:00Z", nil),
	)
	b, err := ResolveBackup(context.Background(), dyn, "velero", config.BackupRef{LatestFrom: &config.LatestFrom{IncludesNamespace: "app"}})
	if err != nil {
		t.Fatal(err)
	}
	if b.Name != "c" {
		t.Fatalf("got %s (empty includedNamespaces covers all)", b.Name)
	}
}

func TestResolveNoneFound(t *testing.T) {
	dyn := newFake(backupObj("a", "Failed", "2026-01-01T00:00:00Z", map[string]string{"velero.io/schedule-name": "daily"}))
	_, err := ResolveBackup(context.Background(), dyn, "velero", config.BackupRef{LatestFrom: &config.LatestFrom{Schedule: "daily"}})
	if err == nil || !strings.Contains(err.Error(), "no Completed backup matches") {
		t.Fatalf("got %v", err)
	}
}

func TestCoversNamespacesWildcard(t *testing.T) {
	for _, inc := range [][]string{nil, {"*"}} {
		if err := CoversNamespaces(&Backup{Name: "b", IncludedNamespaces: inc}, []string{"x", "y"}); err != nil {
			t.Fatalf("%v: %v", inc, err)
		}
	}
}

func TestCoversNamespacesMissing(t *testing.T) {
	err := CoversNamespaces(&Backup{Name: "b", IncludedNamespaces: []string{"x"}}, []string{"x", "y"})
	if err == nil || !strings.Contains(err.Error(), "y") {
		t.Fatalf("got %v", err)
	}
}

func TestRestoreNameTruncates(t *testing.T) {
	if got := RestoreName("nightly", "abc123"); got != "rw-nightly-abc123" {
		t.Fatalf("got %s", got)
	}
	got := RestoreName(strings.Repeat("d", 100), "abc123")
	if len(got) > 63 || !strings.HasPrefix(got, "rw-d") || !strings.HasSuffix(got, "-abc123") {
		t.Fatalf("got %s (%d)", got, len(got))
	}
}

func TestBuildRestoreSpec(t *testing.T) {
	u, err := BuildRestore("rw-d-1", "velero", "b1",
		map[string]string{"b": "rw-b", "a": "rw-a"}, map[string]string{"restorewitness.dev/run": "1"},
		[]string{"services", "secrets"})
	if err != nil {
		t.Fatal(err)
	}
	if u.GetNamespace() != "velero" || u.GetName() != "rw-d-1" || u.GetLabels()["restorewitness.dev/run"] != "1" {
		t.Fatalf("metadata: %v", u.Object)
	}
	spec, _, _ := unstructured.NestedMap(u.Object, "spec")
	if spec["backupName"] != "b1" || spec["restorePVs"] != true || spec["includeClusterResources"] != false {
		t.Fatalf("spec: %v", spec)
	}
	inc, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "includedNamespaces")
	if len(inc) != 2 || inc[0] != "a" || inc[1] != "b" {
		t.Fatalf("included: %v", inc)
	}
	nm, _, _ := unstructured.NestedStringMap(u.Object, "spec", "namespaceMapping")
	if nm["a"] != "rw-a" || nm["b"] != "rw-b" {
		t.Fatalf("mapping: %v", nm)
	}
	ex, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "excludedResources")
	if len(ex) != len(DefaultExcludedResources)+1 || ex[len(ex)-1] != "secrets" || !slices.Equal(ex[:len(DefaultExcludedResources)], DefaultExcludedResources) {
		t.Fatalf("excluded: %v", ex)
	}
}

func restoreObj(phase string, warnings, errs int64) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "velero.io/v1",
		"kind":       "Restore",
		"metadata":   map[string]any{"name": "r1", "namespace": "velero"},
		"status":     map[string]any{"phase": phase, "warnings": warnings, "errors": errs},
	}}
}

func TestWaitRestoreTerminal(t *testing.T) {
	dyn := newFake(restoreObj("InProgress", 0, 0))
	go func() {
		time.Sleep(60 * time.Millisecond)
		u := restoreObj("PartiallyFailed", 2, 1)
		cur, _ := dyn.Resource(RestoreGVR).Namespace("velero").Get(context.Background(), "r1", metav1.GetOptions{})
		u.SetResourceVersion(cur.GetResourceVersion())
		if _, err := dyn.Resource(RestoreGVR).Namespace("velero").Update(context.Background(), u, metav1.UpdateOptions{}); err != nil {
			t.Errorf("update: %v", err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := WaitRestore(ctx, dyn, "velero", "r1", 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if st.Phase != "PartiallyFailed" || st.Warnings != 2 || st.Errors != 1 {
		t.Fatalf("got %+v", st)
	}
	if !IsTerminal(st.Phase) || IsTerminal("InProgress") {
		t.Fatal("IsTerminal wrong")
	}
}

func TestWaitRestoreDeadline(t *testing.T) {
	dyn := newFake(restoreObj("InProgress", 0, 0))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := WaitRestore(ctx, dyn, "velero", "r1", 10*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("got %v", err)
	}
}

func TestBuildRestoreRejectsEmptyMapping(t *testing.T) {
	for _, m := range []map[string]string{nil, {}, {"": "rw-a"}, {"a": ""}} {
		if _, err := BuildRestore("r", "velero", "b", m, nil, nil); err == nil {
			t.Fatalf("mapping %v accepted", m)
		}
	}
}

func TestBuildRestoreRejectsIdentityMapping(t *testing.T) {
	if _, err := BuildRestore("r", "velero", "b", map[string]string{"a": "rw-a", "prod": "prod"}, nil, nil); err == nil {
		t.Fatal("identity mapping accepted")
	}
}

func TestResolveNoCompletionTimestamp(t *testing.T) {
	dyn := newFake(backupObj("b1", "Completed", "", nil))
	_, err := ResolveBackup(context.Background(), dyn, "velero", config.BackupRef{Name: "b1"})
	if err == nil || err.Error() != "backup b1 has no completionTimestamp" {
		t.Fatalf("got %v", err)
	}
	_, err = ResolveBackup(context.Background(), dyn, "velero", config.BackupRef{LatestFrom: &config.LatestFrom{}})
	if err == nil {
		t.Fatal("latestFrom picked backup without timestamp")
	}
}

func TestRestoreNameLongRunID(t *testing.T) {
	if got := RestoreName("d", strings.Repeat("r", 80)); len(got) > 63 {
		t.Fatalf("len %d", len(got))
	}
}

func TestWaitRestoreToleratesTransientNotFound(t *testing.T) {
	dyn := newFake()
	go func() {
		time.Sleep(25 * time.Millisecond)
		if _, err := dyn.Resource(RestoreGVR).Namespace("velero").Create(context.Background(), restoreObj("Completed", 0, 0), metav1.CreateOptions{}); err != nil {
			t.Errorf("create: %v", err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := WaitRestore(ctx, dyn, "velero", "r1", 20*time.Millisecond)
	if err != nil || st.Phase != "Completed" {
		t.Fatalf("got %+v, %v", st, err)
	}
}
