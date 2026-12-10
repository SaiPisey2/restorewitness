// Package scaffold builds a starter drill file from a live namespace.
package scaffold

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	maxConfigMaps = 5
	maxNameLen    = 40
	execRegex     = `^\s*[1-9][0-9]*\s*$`
)

// Options selects the namespace and the backup source; Warn receives skip notices.
type Options struct {
	Namespace, Backup, Schedule string
	Warn                        func(string)
}

type workload struct {
	name     string
	selector string
	spec     corev1.PodSpec
	claims   map[string]bool // volumeClaimTemplate names
}

// Build returns drill YAML for the Deployments and StatefulSets in o.Namespace.
func Build(ctx context.Context, k kubernetes.Interface, o Options) ([]byte, error) {
	if o.Namespace == "" {
		return nil, fmt.Errorf("namespace must not be empty")
	}
	warn := o.Warn
	if warn == nil {
		warn = func(string) {}
	}
	deps, err := k.AppsV1().Deployments(o.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list Deployments: %w", err)
	}
	sts, err := k.AppsV1().StatefulSets(o.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list StatefulSets: %w", err)
	}
	if len(deps.Items)+len(sts.Items) == 0 {
		return nil, fmt.Errorf("no Deployments or StatefulSets in namespace %s", o.Namespace)
	}

	var ws []workload
	add := func(kind, name string, sel *metav1.LabelSelector, spec corev1.PodSpec, claims map[string]bool) {
		if sel == nil || len(sel.MatchLabels) == 0 {
			warn(fmt.Sprintf("skipping %s %s: selector has no matchLabels", kind, name))
			return
		}
		ws = append(ws, workload{name: name, selector: selectorString(sel.MatchLabels), spec: spec, claims: claims})
	}
	for _, d := range deps.Items {
		add("Deployment", d.Name, d.Spec.Selector, d.Spec.Template.Spec, nil)
	}
	for _, s := range sts.Items {
		add("StatefulSet", s.Name, s.Spec.Selector, s.Spec.Template.Spec, claimNames(s))
	}
	if len(ws) == 0 {
		return nil, fmt.Errorf("no usable Deployments or StatefulSets in namespace %s (all skipped)", o.Namespace)
	}

	name, truncated := drillName(o.Namespace)
	q := strconv.Quote
	var b bytes.Buffer
	w := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }

	w("apiVersion: restorewitness.dev/v1alpha1\nkind: Drill\nmetadata:\n  name: %s\n", q(name))
	if truncated {
		w("  # the namespace name is longer than %d characters, so the drill name is truncated\n", maxNameLen)
	}
	w("spec:\n  velero:\n    backup:\n")
	if o.Schedule != "" {
		w("      latestFrom:\n        schedule: %s\n", q(o.Schedule))
	} else {
		w("      name: %s\n", q(o.Backup))
	}
	w("  namespaces: [%s]\n  objectives:\n    rto: 15m\n    rpo: 24h\n  checks:\n", q(o.Namespace))

	used := map[string]bool{}
	unique := func(n string) string {
		c := n
		for i := 2; used[c]; i++ {
			c = n + "-" + strconv.Itoa(i)
		}
		used[c] = true
		return c
	}
	for _, x := range ws {
		w("    - name: %s\n      podsReady: {namespace: %s, selector: %s, min: 1}\n",
			q(unique(x.name+"-ready")), q(o.Namespace), q(x.selector))
	}
	for _, cm := range configMaps(ws) {
		w("    - name: %s\n      resourceExists: {namespace: %s, apiVersion: v1, kind: ConfigMap, name: %s}\n",
			q(unique("configmap-"+cm)), q(o.Namespace), q(cm))
	}

	x, container, mount, found := dataWorkload(ws)
	if found {
		w("    # replace with a real data query; the image needs sh\n")
		w("    - name: %s\n      exec:\n        namespace: %s\n        selector: %s\n        container: %s\n",
			q(unique("data-present")), q(o.Namespace), q(x.selector), q(container))
		w("        command: [\"sh\", \"-c\", %s]\n", q("ls -A "+shellQuote(mount)+" | wc -l"))
		w("        expect: {exitCode: 0, stdoutRegex: %s}\n        redact: true\n", q(execRegex))
	} else {
		x = ws[0]
		w("    # replace with a real data query: this placeholder fails on purpose\n")
		w("    - name: %s\n      exec:\n        namespace: %s\n        selector: %s\n",
			q(unique("data-present")), q(o.Namespace), q(x.selector))
		w("        command: [\"sh\", \"-c\", %s]\n", q(placeholder))
		w("        expect: {exitCode: 0}\n        redact: true\n")
	}
	return b.Bytes(), nil
}

// placeholder fails so an unedited scaffold can never PASS.
const placeholder = "echo 'replace this check with a real data query' >&2; exit 1"

func claimNames(s appsv1.StatefulSet) map[string]bool {
	m := map[string]bool{}
	for _, c := range s.Spec.VolumeClaimTemplates {
		m[c.Name] = true
	}
	return m
}

func selectorString(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + m[k]
	}
	return strings.Join(parts, ",")
}

func drillName(ns string) (string, bool) {
	if len(ns) <= maxNameLen {
		return ns, false
	}
	return strings.TrimRight(ns[:maxNameLen], "-"), true
}

// dataWorkload returns the first workload with a container mounting a PVC or volumeClaimTemplate.
func dataWorkload(ws []workload) (workload, string, string, bool) {
	for _, w := range ws {
		persistent := map[string]bool{}
		for n := range w.claims {
			persistent[n] = true
		}
		for _, v := range w.spec.Volumes {
			if v.PersistentVolumeClaim != nil {
				persistent[v.Name] = true
			}
		}
		for _, c := range w.spec.Containers {
			for _, m := range c.VolumeMounts {
				if persistent[m.Name] {
					return w, c.Name, m.MountPath, true
				}
			}
		}
	}
	return workload{}, "", "", false
}

// configMaps lists up to maxConfigMaps distinct non-optional ConfigMap names the pod templates reference.
func configMaps(ws []workload) []string {
	var out []string
	seen := map[string]bool{}
	add := func(n string, optional *bool) {
		if n == "" || seen[n] || len(out) >= maxConfigMaps || (optional != nil && *optional) {
			return
		}
		seen[n] = true
		out = append(out, n)
	}
	for _, w := range ws {
		for _, v := range w.spec.Volumes {
			if v.ConfigMap != nil {
				add(v.ConfigMap.Name, v.ConfigMap.Optional)
			}
			if v.Projected != nil {
				for _, s := range v.Projected.Sources {
					if s.ConfigMap != nil {
						add(s.ConfigMap.Name, s.ConfigMap.Optional)
					}
				}
			}
		}
		cs := append(append([]corev1.Container{}, w.spec.InitContainers...), w.spec.Containers...)
		for _, c := range cs {
			for _, ef := range c.EnvFrom {
				if ef.ConfigMapRef != nil {
					add(ef.ConfigMapRef.Name, ef.ConfigMapRef.Optional)
				}
			}
			for _, e := range c.Env {
				if e.ValueFrom != nil && e.ValueFrom.ConfigMapKeyRef != nil {
					add(e.ValueFrom.ConfigMapKeyRef.Name, e.ValueFrom.ConfigMapKeyRef.Optional)
				}
			}
		}
	}
	return out
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
