package checks

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

const forwardReadyTimeout = 10 * time.Second

// forwardSetupError marks a failure to build the port-forward transport, which is an error rather than a failed check.
type forwardSetupError struct{ err error }

func (e *forwardSetupError) Error() string { return e.err.Error() }
func (e *forwardSetupError) Unwrap() error { return e.err }

type spdyForwarder struct {
	cfg *rest.Config
	k   kubernetes.Interface
}

// NewSPDYForwarder returns a Forwarder that port-forwards over SPDY to a loopback port.
func NewSPDYForwarder(cfg *rest.Config, k kubernetes.Interface) Forwarder {
	return &spdyForwarder{cfg: cfg, k: k}
}

func (s *spdyForwarder) Forward(ctx context.Context, ns, pod string, port int) (string, func(), error) {
	req := s.k.CoreV1().RESTClient().Post().Resource("pods").Namespace(ns).Name(pod).SubResource("portforward")
	rt, upgrader, err := spdy.RoundTripperFor(s.cfg)
	if err != nil {
		return "", nil, &forwardSetupError{err}
	}
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: rt}, http.MethodPost, req.URL())
	stop, ready := make(chan struct{}), make(chan struct{})
	fw, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"}, []string{fmt.Sprintf("0:%d", port)}, stop, ready, io.Discard, io.Discard)
	if err != nil {
		return "", nil, &forwardSetupError{err}
	}
	done := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		defer close(done)
		errCh <- fw.ForwardPorts()
	}()
	closeFn := sync.OnceFunc(func() {
		close(stop)
		<-done
	})
	select {
	case <-ready:
		ports, err := fw.GetPorts()
		if err != nil || len(ports) == 0 {
			closeFn()
			return "", nil, fmt.Errorf("no forwarded port: %v", err)
		}
		return fmt.Sprintf("127.0.0.1:%d", ports[0].Local), closeFn, nil
	case err := <-errCh:
		if err == nil {
			err = fmt.Errorf("port-forward ended before it was ready")
		}
		return "", nil, err
	case <-ctx.Done():
		closeFn()
		return "", nil, ctx.Err()
	case <-time.After(forwardReadyTimeout):
		closeFn()
		return "", nil, fmt.Errorf("port-forward not ready after %s", forwardReadyTimeout)
	}
}
