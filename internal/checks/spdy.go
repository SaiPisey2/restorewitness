package checks

import (
	"bytes"
	"context"
	"errors"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/util/exec"
)

const captureCap = 1 << 20

type spdyExecutor struct {
	cfg *rest.Config
	k   kubernetes.Interface
}

// NewSPDYExecutor returns an Executor that runs commands over SPDY.
func NewSPDYExecutor(cfg *rest.Config, k kubernetes.Interface) Executor {
	return &spdyExecutor{cfg: cfg, k: k}
}

// limitWriter keeps at most captureCap bytes and discards the rest.
type limitWriter struct{ buf bytes.Buffer }

func (w *limitWriter) Write(p []byte) (int, error) {
	if room := captureCap - w.buf.Len(); room > 0 {
		w.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (s *spdyExecutor) Exec(ctx context.Context, ns, pod, container string, cmd []string) ([]byte, []byte, int, error) {
	req := s.k.CoreV1().RESTClient().Post().Resource("pods").Name(pod).Namespace(ns).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{Container: container, Command: cmd, Stdout: true, Stderr: true}, scheme.ParameterCodec)
	ex, err := remotecommand.NewSPDYExecutor(s.cfg, "POST", req.URL())
	if err != nil {
		return nil, nil, 0, err
	}
	var out, errw limitWriter
	err = ex.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: &out, Stderr: &errw})
	var ee exec.ExitError
	if errors.As(err, &ee) && ee.Exited() {
		return out.buf.Bytes(), errw.buf.Bytes(), ee.ExitStatus(), nil
	}
	if err != nil {
		return nil, nil, 0, err
	}
	return out.buf.Bytes(), errw.buf.Bytes(), 0, nil
}
