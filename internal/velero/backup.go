// Package velero resolves Velero backups and drives Restore objects via the dynamic client.
package velero

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/config"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

// BackupGVR is the Velero Backup resource.
var BackupGVR = schema.GroupVersionResource{Group: "velero.io", Version: "v1", Resource: "backups"}

// RestoreGVR is the Velero Restore resource.
var RestoreGVR = schema.GroupVersionResource{Group: "velero.io", Version: "v1", Resource: "restores"}

const scheduleLabel = "velero.io/schedule-name"

// Backup is the subset of a Velero Backup the drill needs.
type Backup struct {
	Name               string
	Phase              string
	Completion         time.Time
	IncludedNamespaces []string
	Labels             map[string]string
}

func fromUnstructured(u *unstructured.Unstructured) *Backup {
	phase, _, _ := unstructured.NestedString(u.Object, "status", "phase")
	ts, _, _ := unstructured.NestedString(u.Object, "status", "completionTimestamp")
	inc, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "includedNamespaces")
	b := &Backup{Name: u.GetName(), Phase: phase, IncludedNamespaces: inc, Labels: u.GetLabels()}
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		b.Completion = t
	}
	return b
}

// ResolveBackup returns the named Completed backup, or the newest Completed one matching latestFrom.
func ResolveBackup(ctx context.Context, dyn dynamic.Interface, ns string, ref config.BackupRef) (*Backup, error) {
	if ref.Name != "" {
		u, err := dyn.Resource(BackupGVR).Namespace(ns).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("get backup %s: %w", ref.Name, err)
		}
		b := fromUnstructured(u)
		if b.Phase != "Completed" {
			return nil, fmt.Errorf("backup %s phase is %s, want Completed", b.Name, b.Phase)
		}
		if b.Completion.IsZero() {
			return nil, fmt.Errorf("backup %s has no completionTimestamp", b.Name)
		}
		return b, nil
	}
	lf := ref.LatestFrom
	if lf == nil {
		return nil, fmt.Errorf("backup ref needs name or latestFrom")
	}
	list, err := dyn.Resource(BackupGVR).Namespace(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list backups: %w", err)
	}
	var best *Backup
	for i := range list.Items {
		b := fromUnstructured(&list.Items[i])
		if b.Phase != "Completed" || b.Completion.IsZero() {
			continue
		}
		if lf.Schedule != "" && b.Labels[scheduleLabel] != lf.Schedule {
			continue
		}
		if lf.IncludesNamespace != "" && CoversNamespaces(b, []string{lf.IncludesNamespace}) != nil {
			continue
		}
		if best == nil || b.Completion.After(best.Completion) {
			best = b
		}
	}
	if best == nil {
		return nil, fmt.Errorf("no Completed backup matches")
	}
	return best, nil
}

// CoversNamespaces errors if the backup does not include every namespace in nss.
func CoversNamespaces(b *Backup, nss []string) error {
	if len(b.IncludedNamespaces) == 0 || slices.Contains(b.IncludedNamespaces, "*") {
		return nil
	}
	for _, n := range nss {
		if !slices.Contains(b.IncludedNamespaces, n) {
			return fmt.Errorf("backup %s does not include namespace %s", b.Name, n)
		}
	}
	return nil
}
