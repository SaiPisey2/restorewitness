package kube

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestClusterID(t *testing.T) {
	k := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: "abc-123"}})
	id, err := ClusterID(context.Background(), k)
	if err != nil || id != "abc-123" {
		t.Fatalf("got %q, %v", id, err)
	}
}
