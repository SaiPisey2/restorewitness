package sandbox

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/SaiPisey2/restorewitness/internal/velero"
)

// SweepResult lists what Sweep deleted (or would delete in dry-run).
type SweepResult struct{ Namespaces, Restores []string }

// Sweep removes sandbox namespaces and Restores older than olderThan.
func Sweep(ctx context.Context, k kubernetes.Interface, dyn dynamic.Interface, veleroNS string, olderThan time.Duration, now time.Time, dryRun bool) (SweepResult, error) {
	var res SweepResult
	cutoff := now.Add(-olderThan)
	sel := metav1.ListOptions{LabelSelector: LabelSandbox + "=true"}

	nss, err := k.CoreV1().Namespaces().List(ctx, sel)
	if err != nil {
		return res, fmt.Errorf("list namespaces: %w", err)
	}
	for _, n := range nss.Items {
		if !isSandbox(n.Labels, "") || !n.CreationTimestamp.Time.Before(cutoff) {
			continue
		}
		if !dryRun {
			if err := k.CoreV1().Namespaces().Delete(ctx, n.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return res, fmt.Errorf("delete namespace %s: %w", n.Name, err)
			}
		}
		res.Namespaces = append(res.Namespaces, n.Name)
	}

	rs, err := dyn.Resource(velero.RestoreGVR).Namespace(veleroNS).List(ctx, sel)
	if err != nil {
		return res, fmt.Errorf("list restores: %w", err)
	}
	for _, r := range rs.Items {
		if !isSandbox(r.GetLabels(), "") || !r.GetCreationTimestamp().Time.Before(cutoff) {
			continue
		}
		if !dryRun {
			if err := dyn.Resource(velero.RestoreGVR).Namespace(veleroNS).Delete(ctx, r.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return res, fmt.Errorf("delete restore %s: %w", r.GetName(), err)
			}
		}
		res.Restores = append(res.Restores, r.GetName())
	}
	return res, nil
}
