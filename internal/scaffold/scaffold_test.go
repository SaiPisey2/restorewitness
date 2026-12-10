package scaffold

import (
	"context"
	"fmt"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/SaiPisey2/restorewitness/internal/config"
)

func sel(kv map[string]string) *metav1.LabelSelector { return &metav1.LabelSelector{MatchLabels: kv} }

func deploy(name string, labels map[string]string, spec corev1.PodSpec) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop"},
		Spec: appsv1.DeploymentSpec{
			Selector: sel(labels),
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: spec},
		},
	}
}

func pvcVol(name, claim string) corev1.Volume {
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}
}

func cmVol(name, cm string) corev1.Volume {
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: cm}}}}
}

func build(t *testing.T, objs ...any) ([]byte, *config.Drill, error) {
	t.Helper()
	cs := fake.NewSimpleClientset()
	for _, o := range objs {
		switch v := o.(type) {
		case *appsv1.Deployment:
			cs.AppsV1().Deployments(v.Namespace).Create(context.Background(), v, metav1.CreateOptions{})
		case *appsv1.StatefulSet:
			cs.AppsV1().StatefulSets(v.Namespace).Create(context.Background(), v, metav1.CreateOptions{})
		}
	}
	out, err := Build(context.Background(), cs, Options{Namespace: "shop", Schedule: "nightly"})
	if err != nil {
		return nil, nil, err
	}
	d, perr := config.Parse(out)
	if perr != nil {
		t.Fatalf("generated file does not parse: %v\n%s", perr, out)
	}
	return out, d, nil
}

func TestScaffoldParses(t *testing.T) {
	mount := []corev1.VolumeMount{{Name: "data", MountPath: "/var/lib/it's data"}}
	cases := []struct {
		name     string
		objs     []any
		wantExec string // substring of the exec command
		comment  string
	}{
		{
			name: "deployment with pvc",
			objs: []any{deploy("web", map[string]string{"app": "web"}, corev1.PodSpec{
				Volumes:    []corev1.Volume{pvcVol("data", "web-data")},
				Containers: []corev1.Container{{Name: "web", VolumeMounts: mount}},
			})},
			wantExec: `ls -A '/var/lib/it'\''s data' | wc -l`,
			comment:  "# replace with a real data query",
		},
		{
			name: "statefulset with volumeClaimTemplate",
			objs: []any{&appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "shop"},
				Spec: appsv1.StatefulSetSpec{
					Selector:             sel(map[string]string{"app": "db"}),
					VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Name: "data"}}},
					Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "db", VolumeMounts: mount}},
					}},
				},
			}},
			wantExec: "ls -A",
			comment:  "# replace with a real data query",
		},
		{
			name: "workload without volumes",
			objs: []any{deploy("web", map[string]string{"app": "web"}, corev1.PodSpec{
				Containers: []corev1.Container{{Name: "web"}},
			})},
			wantExec: "sh -c echo 'replace this check with a real data query' >&2; exit 1",
			comment:  "# replace with a real data query: this placeholder fails on purpose",
		},
		{
			name: "configmap mount does not count",
			objs: []any{deploy("web", map[string]string{"app": "web"}, corev1.PodSpec{
				Volumes:    []corev1.Volume{cmVol("data", "cfg")},
				Containers: []corev1.Container{{Name: "web", VolumeMounts: mount}},
			})},
			wantExec: "exit 1",
			comment:  "this placeholder fails on purpose",
		},
		{
			name: "label values needing quotes",
			objs: []any{deploy("web", map[string]string{"enabled": "true", "version": "1.0", "z": "null"}, corev1.PodSpec{
				Containers: []corev1.Container{{Name: "web"}},
			})},
			wantExec: "exit 1",
			comment:  "this placeholder fails on purpose",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, d, err := build(t, c.objs...)
			if err != nil {
				t.Fatal(err)
			}
			s := string(out)
			ex := d.Spec.Checks[len(d.Spec.Checks)-1].Exec
			if ex == nil || !strings.Contains(strings.Join(ex.Command, " "), c.wantExec) {
				t.Fatalf("exec command %+v lacks %q in:\n%s", ex, c.wantExec, s)
			}
			if !strings.Contains(s, c.comment) {
				t.Fatalf("missing %q in:\n%s", c.comment, s)
			}
			if d.Metadata.Name != "shop" || d.Spec.Velero.Backup.LatestFrom == nil || d.Spec.Velero.Backup.LatestFrom.Schedule != "nightly" {
				t.Fatalf("bad header: %+v", d)
			}
			if d.Spec.Objectives.RTO.Duration.String() != "15m0s" || d.Spec.Objectives.RPO.Duration.String() != "24h0m0s" {
				t.Fatalf("objectives: %+v", d.Spec.Objectives)
			}
			if d.Spec.Checks[0].PodsReady == nil || d.Spec.Checks[0].PodsReady.Min != 1 {
				t.Fatalf("first check: %+v", d.Spec.Checks[0])
			}
		})
	}
}

func TestScaffoldSelectorSortedAndQuoted(t *testing.T) {
	_, d, err := build(t, deploy("web", map[string]string{"z": "null", "enabled": "true", "version": "1.0"}, corev1.PodSpec{Containers: []corev1.Container{{Name: "web"}}}))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Spec.Checks[0].PodsReady.Selector; got != "enabled=true,version=1.0,z=null" {
		t.Fatalf("selector %q", got)
	}
}

func TestScaffoldBackupName(t *testing.T) {
	cs := fake.NewSimpleClientset(deploy("web", map[string]string{"app": "web"}, corev1.PodSpec{Containers: []corev1.Container{{Name: "web"}}}))
	out, err := Build(context.Background(), cs, Options{Namespace: "shop", Backup: "nightly-2026"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := config.Parse(out)
	if err != nil || d.Spec.Velero.Backup.Name != "nightly-2026" {
		t.Fatalf("%v %+v", err, d)
	}
}

func TestScaffoldNoWorkloads(t *testing.T) {
	_, _, err := build(t)
	if err == nil || err.Error() != "no Deployments or StatefulSets in namespace shop" {
		t.Fatalf("got %v", err)
	}
}

func TestScaffoldSkipsExpressionOnlySelectors(t *testing.T) {
	expr := deploy("expr", nil, corev1.PodSpec{Containers: []corev1.Container{{Name: "x"}}})
	expr.Spec.Selector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "a", Operator: metav1.LabelSelectorOpExists}}}
	ok := deploy("ok", map[string]string{"app": "ok"}, corev1.PodSpec{Containers: []corev1.Container{{Name: "x"}}})
	cs := fake.NewSimpleClientset(expr, ok)
	var warns []string
	out, err := Build(context.Background(), cs, Options{Namespace: "shop", Schedule: "n", Warn: func(s string) { warns = append(warns, s) }})
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "expr") {
		t.Fatalf("warns %v", warns)
	}
	if strings.Contains(string(out), "expr-ready") {
		t.Fatalf("skipped workload present:\n%s", out)
	}
}

func TestScaffoldConfigMapsCapped(t *testing.T) {
	var vols []corev1.Volume
	var from []corev1.EnvFromSource
	for i := 0; i < 8; i++ {
		vols = append(vols, cmVol(fmt.Sprintf("v%d", i), fmt.Sprintf("cm-%d", i)))
	}
	from = append(from, corev1.EnvFromSource{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cm-env"}}})
	_, d, err := build(t, deploy("web", map[string]string{"app": "web"}, corev1.PodSpec{
		Volumes: vols, Containers: []corev1.Container{{Name: "web", EnvFrom: from}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range d.Spec.Checks {
		if c.ResourceExists != nil {
			n++
			if c.ResourceExists.Kind != "ConfigMap" || c.ResourceExists.APIVersion != "v1" {
				t.Fatalf("%+v", c.ResourceExists)
			}
		}
	}
	if n != 5 {
		t.Fatalf("got %d resourceExists checks, want 5", n)
	}
}

func TestScaffoldLongNamespaceTruncated(t *testing.T) {
	ns := strings.Repeat("a", 39) + "-" + strings.Repeat("b", 10)
	w := deploy("web", map[string]string{"app": "web"}, corev1.PodSpec{Containers: []corev1.Container{{Name: "web"}}})
	w.Namespace = ns
	cs := fake.NewSimpleClientset(w)
	out, err := Build(context.Background(), cs, Options{Namespace: ns, Schedule: "n"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := config.Parse(out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if d.Metadata.Name != strings.Repeat("a", 39) || d.Spec.Namespaces[0] != ns {
		t.Fatalf("name %q ns %v", d.Metadata.Name, d.Spec.Namespaces)
	}
	if !strings.Contains(string(out), "truncated") {
		t.Fatal("no truncation note")
	}
}

func TestScaffoldReadOnly(t *testing.T) {
	cs := fake.NewSimpleClientset(deploy("web", map[string]string{"app": "web"}, corev1.PodSpec{Containers: []corev1.Container{{Name: "web"}}}))
	if _, err := Build(context.Background(), cs, Options{Namespace: "shop", Schedule: "n"}); err != nil {
		t.Fatal(err)
	}
	for _, a := range cs.Actions() {
		if a.GetVerb() != "get" && a.GetVerb() != "list" {
			t.Fatalf("non-read action %s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}
