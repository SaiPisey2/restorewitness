// Package sandbox manages the throwaway namespaces restores land in.
package sandbox

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
)

const (
	LabelSandbox = "restorewitness.dev/sandbox"
	LabelRun     = "restorewitness.dev/run"
	LabelDrill   = "restorewitness.dev/drill"

	denyAllName = "rw-deny-all"
	runIDChars  = "abcdefghijklmnopqrstuvwxyz0123456789"
)

// Labels returns the labels stamped on every sandbox resource.
func Labels(drill, runID string) map[string]string {
	return map[string]string{LabelSandbox: "true", LabelRun: runID, LabelDrill: drill}
}

// NewRunID returns a random 6-char [a-z0-9] id.
func NewRunID() string {
	b := make([]byte, 6)
	max := big.NewInt(int64(len(runIDChars)))
	for i := range b {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			panic(err) // crypto/rand failure is unrecoverable
		}
		b[i] = runIDChars[n.Int64()]
	}
	return string(b)
}

// Names maps each source namespace to its sandbox name <prefix><src>-<runID>.
func Names(prefix string, sources []string, runID string) (map[string]string, error) {
	out := make(map[string]string, len(sources))
	used := map[string]string{}
	for _, src := range sources {
		if _, dup := out[src]; dup {
			return nil, fmt.Errorf("duplicate source namespace %q", src)
		}
		part := src
		if max := 63 - len(prefix) - 1 - len(runID); len(part) > max {
			if max < 1 {
				return nil, fmt.Errorf("prefix %q too long", prefix)
			}
			part = strings.TrimRight(part[:max], "-")
		}
		name := prefix + part + "-" + runID
		if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
			return nil, fmt.Errorf("sandbox name %q invalid: %s", name, strings.Join(errs, "; "))
		}
		if prev, ok := used[name]; ok {
			return nil, fmt.Errorf("sandbox name collision: %q and %q both map to %q", prev, src, name)
		}
		used[name] = src
		out[src] = name
	}
	return out, nil
}

// Gate refuses any target that lacks the prefix, is a source, or already exists.
func Gate(ctx context.Context, k kubernetes.Interface, prefix string, mapping map[string]string) error {
	for src, tgt := range mapping {
		if prefix == "" || !strings.HasPrefix(tgt, prefix) {
			return fmt.Errorf("safety gate: sandbox %q lacks required prefix %q", tgt, prefix)
		}
		if _, isSrc := mapping[tgt]; isSrc || tgt == src {
			return fmt.Errorf("safety gate: sandbox %q equals a source namespace", tgt)
		}
		_, err := k.CoreV1().Namespaces().Get(ctx, tgt, metav1.GetOptions{})
		if err == nil {
			return fmt.Errorf("safety gate: sandbox namespace %q already exists", tgt)
		}
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("safety gate: checking %q: %w", tgt, err)
		}
	}
	return nil
}

// Create makes the labelled sandbox namespaces and optional deny-all policies.
func Create(ctx context.Context, k kubernetes.Interface, mapping map[string]string, drill, runID string, denyAll bool) error {
	for _, tgt := range mapping {
		n := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: tgt, Labels: Labels(drill, runID)}}
		if _, err := k.CoreV1().Namespaces().Create(ctx, n, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create namespace %s: %w", tgt, err)
		}
		if !denyAll {
			continue
		}
		np := &networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: denyAllName, Namespace: tgt, Labels: Labels(drill, runID)},
			Spec: networkingv1.NetworkPolicySpec{
				PodSelector: metav1.LabelSelector{},
				PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
			},
		}
		if _, err := k.NetworkingV1().NetworkPolicies(tgt).Create(ctx, np, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create network policy in %s: %w", tgt, err)
		}
	}
	return nil
}

// isSandbox reports whether labels mark a sandbox, of runID when runID is non-empty.
func isSandbox(labels map[string]string, runID string) bool {
	if labels[LabelSandbox] != "true" || labels[LabelRun] == "" {
		return false
	}
	return runID == "" || labels[LabelRun] == runID
}

// Cleanup deletes only namespaces that are sandboxes of runID.
func Cleanup(ctx context.Context, k kubernetes.Interface, mapping map[string]string, runID string) []error {
	var errs []error
	for _, tgt := range mapping {
		n, err := k.CoreV1().Namespaces().Get(ctx, tgt, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("get namespace %s: %w", tgt, err))
			continue
		}
		if runID == "" || !isSandbox(n.Labels, runID) {
			errs = append(errs, fmt.Errorf("refusing to delete %s: not a sandbox of run %s", tgt, runID))
			continue
		}
		if err := k.CoreV1().Namespaces().Delete(ctx, tgt, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete namespace %s: %w", tgt, err))
		}
	}
	return errs
}
