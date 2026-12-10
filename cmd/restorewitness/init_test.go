package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/SaiPisey2/restorewitness/internal/config"
)

func useFakeInit(t *testing.T) {
	t.Helper()
	cs := fake.NewSimpleClientset(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop"},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web"}}}},
		},
	})
	old := initClient
	initClient = func(string, string) (kubernetes.Interface, error) { return cs, nil }
	t.Cleanup(func() { initClient = old })
}

func TestInitFlagValidation(t *testing.T) {
	useFakeInit(t)
	cases := [][]string{
		{"init", "--schedule", "n"},
		{"init", "--namespace", "shop"},
		{"init", "--namespace", "shop", "--backup", "b", "--schedule", "n"},
	}
	for _, args := range cases {
		if code, _, _ := runMain(args...); code != 3 {
			t.Errorf("%v: exit %d, want 3", args, code)
		}
	}
}

func TestInitStdout(t *testing.T) {
	useFakeInit(t)
	code, out, stderr := runMain("init", "--namespace", "shop", "--schedule", "nightly")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if _, err := config.Parse([]byte(out)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestInitOutputFileRefusesOverwrite(t *testing.T) {
	useFakeInit(t)
	p := filepath.Join(t.TempDir(), "drill.yaml")
	if code, _, stderr := runMain("init", "--namespace", "shop", "--backup", "b1", "-o", p); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if _, err := config.Load(p); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(p)
	code, _, stderr := runMain("init", "--namespace", "shop", "--backup", "b2", "-o", p)
	after, _ := os.ReadFile(p)
	if code != 3 || !strings.Contains(stderr, "already exists") || string(before) != string(after) {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
}

func TestInitNoWorkloadsExit2(t *testing.T) {
	useFakeInit(t)
	code, _, stderr := runMain("init", "--namespace", "empty", "--schedule", "n")
	if code != 2 || !strings.Contains(stderr, "no Deployments or StatefulSets in namespace empty") {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
}

func TestInitRemovesPartialFileOnWriteError(t *testing.T) {
	useFakeInit(t)
	old := initWrite
	initWrite = func(f *os.File, b []byte) error {
		_, _ = f.Write(b[:len(b)/2])
		return errors.New("disk full")
	}
	t.Cleanup(func() { initWrite = old })
	p := filepath.Join(t.TempDir(), "drill.yaml")
	code, _, stderr := runMain("init", "--namespace", "shop", "--backup", "b1", "-o", p)
	if code != 2 || !strings.Contains(stderr, "disk full") {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("partial file left behind: %v", err)
	}
}
