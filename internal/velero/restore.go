package velero

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
)

// DefaultExcludedResources are never restored into a sandbox (spec §10.1).
var DefaultExcludedResources = []string{
	"networkpolicies.networking.k8s.io",
	"ingresses.networking.k8s.io",
	"ingresses.extensions",
	"services",
	"cronjobs.batch",
	"jobs.batch",
	"httproutes.gateway.networking.k8s.io",
	"gateways.gateway.networking.k8s.io",
	"certificates.cert-manager.io",
	"issuers.cert-manager.io",
	"orders.acme.cert-manager.io",
	"challenges.acme.cert-manager.io",
}

// RestoreStatus is the subset of Restore status the drill reads.
type RestoreStatus struct {
	Phase    string
	Warnings int
	Errors   int
}

// RestoreName returns rw-<drill>-<runID>, truncating drill to fit 63 characters.
func RestoreName(drill, runID string) string {
	room := 63 - len("rw-") - len("-") - len(runID)
	if room < 1 {
		n := "rw-" + runID
		if len(n) > 63 {
			n = n[:63]
		}
		return n
	}
	if len(drill) > room {
		drill = strings.TrimRight(drill[:room], "-.")
	}
	return "rw-" + drill + "-" + runID
}

// BuildRestore builds a Restore object that maps source namespaces into sandboxes.
func BuildRestore(name, veleroNS, backup string, mapping, labels map[string]string, extraExcluded []string) (*unstructured.Unstructured, error) {
	if len(mapping) == 0 {
		return nil, fmt.Errorf("restore %s: empty namespace mapping would restore into source namespaces", name)
	}
	for k, v := range mapping {
		if k == "" || v == "" {
			return nil, fmt.Errorf("restore %s: empty namespace in mapping %q -> %q", name, k, v)
		}
		if k == v {
			return nil, fmt.Errorf("restore %s: namespace %s maps to itself", name, k)
		}
	}
	included := make([]any, 0, len(mapping))
	nm := make(map[string]any, len(mapping))
	keys := make([]string, 0, len(mapping))
	for k := range mapping {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		included = append(included, k)
		nm[k] = mapping[k]
	}
	var excluded []any
	seen := map[string]bool{}
	for _, r := range append(slices.Clone(DefaultExcludedResources), extraExcluded...) {
		if !seen[r] {
			seen[r] = true
			excluded = append(excluded, r)
		}
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "velero.io/v1",
		"kind":       "Restore",
		"metadata":   map[string]any{"name": name, "namespace": veleroNS},
		"spec": map[string]any{
			"backupName":              backup,
			"includedNamespaces":      included,
			"namespaceMapping":        nm,
			"restorePVs":              true,
			"includeClusterResources": false,
			"excludedResources":       excluded,
		},
	}}
	u.SetLabels(labels)
	return u, nil
}

// IsTerminal reports whether a Restore phase is final.
func IsTerminal(phase string) bool {
	switch phase {
	case "Completed", "PartiallyFailed", "Failed", "FailedValidation":
		return true
	}
	return false
}

// CreateRestore creates the Restore in its own namespace.
func CreateRestore(ctx context.Context, dyn dynamic.Interface, u *unstructured.Unstructured) error {
	_, err := dyn.Resource(RestoreGVR).Namespace(u.GetNamespace()).Create(ctx, u, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create restore %s: %w", u.GetName(), err)
	}
	return nil
}

// GetRestore reads the Restore status.
func GetRestore(ctx context.Context, dyn dynamic.Interface, ns, name string) (RestoreStatus, error) {
	u, err := dyn.Resource(RestoreGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return RestoreStatus{}, fmt.Errorf("get restore %s: %w", name, err)
	}
	phase, _, _ := unstructured.NestedString(u.Object, "status", "phase")
	w, _, _ := unstructured.NestedInt64(u.Object, "status", "warnings")
	e, _, _ := unstructured.NestedInt64(u.Object, "status", "errors")
	return RestoreStatus{Phase: phase, Warnings: int(w), Errors: int(e)}, nil
}

// WaitRestore polls until the Restore reaches a terminal phase or ctx ends.
func WaitRestore(ctx context.Context, dyn dynamic.Interface, ns, name string, interval time.Duration) (RestoreStatus, error) {
	t := time.NewTicker(interval)
	defer t.Stop()
	fails := 0
	for {
		st, err := GetRestore(ctx, dyn, ns, name)
		if err != nil {
			fails++
			if fails > 3 {
				return st, err
			}
		} else if fails = 0; IsTerminal(st.Phase) {
			return st, nil
		}
		select {
		case <-ctx.Done():
			return st, fmt.Errorf("waiting for restore %s (phase %q): %w", name, st.Phase, ctx.Err())
		case <-t.C:
		}
	}
}

// DeleteRestore deletes the Restore, ignoring NotFound.
func DeleteRestore(ctx context.Context, dyn dynamic.Interface, ns, name string) error {
	err := dyn.Resource(RestoreGVR).Namespace(ns).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete restore %s: %w", name, err)
	}
	return nil
}
