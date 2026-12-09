package checks

import (
	"context"
	"fmt"
	"sort"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/SaiPisey2/restorewitness/internal/config"
)

func podReady(p *corev1.Pod) bool {
	if p.DeletionTimestamp != nil {
		return false
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// readyPods lists Ready pods matching selector, sorted by name.
func readyPods(ctx context.Context, env Env, ns, selector string) ([]corev1.Pod, error) {
	l, err := env.Kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	var out []corev1.Pod
	for i := range l.Items {
		if podReady(&l.Items[i]) {
			out = append(out, l.Items[i])
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func runPodsReady(ctx context.Context, env Env, p *config.PodsReady) Result {
	ns, err := env.sandboxNS(p.Namespace)
	if err != nil {
		return errResult("%v", err)
	}
	ready, err := readyPods(ctx, env, ns, p.Selector)
	if err != nil {
		return errResult("list pods: %v", err)
	}
	min := p.Min
	if min < 1 {
		min = config.DefaultPodsReadyMin
	}
	if len(ready) < min {
		return Result{Status: StatusFail, Message: fmt.Sprintf("%d ready pods, want at least %d", len(ready), min)}
	}
	return Result{Status: StatusPass, Message: fmt.Sprintf("%d ready pods", len(ready))}
}
