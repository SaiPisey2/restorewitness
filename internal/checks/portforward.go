package checks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

// forwardTimeout bounds the dial and the wait for the listener; a variable so tests can shorten it.
var forwardTimeout = 10 * time.Second

// forwardSetupError marks a failure to build or authorise the port-forward, which is an error rather than a failed check.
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
	return forwardVia(ctx, dialer, port)
}

// deniedDial reports whether a dial error is a permission or request problem; client-go flattens
// the error inside ForwardPorts, so the dial happens here where the typed error is still intact.
func deniedDial(err error) bool {
	if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) || apierrors.IsUnauthorized(err) {
		return true
	}
	// A response that is not a decodable Status arrives as text.
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "forbidden") || strings.Contains(m, " 403 ")
}

// dialedConn hands the already-open connection to the port forwarder, once.
type dialedConn struct {
	conn     httpstream.Connection
	protocol string
	used     bool
}

func (d *dialedConn) Dial(...string) (httpstream.Connection, string, error) {
	if d.used {
		return nil, "", errors.New("connection already used")
	}
	d.used = true
	return d.conn, d.protocol, nil
}

type dialResult struct {
	conn     httpstream.Connection
	protocol string
	err      error
}

func forwardVia(ctx context.Context, dialer httpstream.Dialer, port int) (string, func(), error) {
	dialCh := make(chan dialResult, 1)
	go func() {
		c, p, err := dialer.Dial(portforward.PortForwardProtocolV1Name)
		dialCh <- dialResult{c, p, err}
	}()
	timer := time.NewTimer(forwardTimeout)
	defer timer.Stop()
	var dr dialResult
	select {
	case dr = <-dialCh:
	case <-ctx.Done():
		go closeLate(dialCh)
		return "", nil, ctx.Err()
	case <-timer.C:
		go closeLate(dialCh)
		return "", nil, fmt.Errorf("port-forward dial timed out after %s", forwardTimeout)
	}
	if dr.err != nil {
		if deniedDial(dr.err) {
			return "", nil, &forwardSetupError{dr.err}
		}
		return "", nil, fmt.Errorf("error upgrading connection: %w", dr.err)
	}
	if dr.protocol != portforward.PortForwardProtocolV1Name {
		dr.conn.Close()
		return "", nil, fmt.Errorf("unable to negotiate port-forward protocol, server returned %q", dr.protocol)
	}

	stop, ready := make(chan struct{}), make(chan struct{})
	fw, err := portforward.NewOnAddresses(&dialedConn{conn: dr.conn, protocol: dr.protocol}, []string{"127.0.0.1"},
		[]string{fmt.Sprintf("0:%d", port)}, stop, ready, io.Discard, io.Discard)
	if err != nil {
		dr.conn.Close()
		return "", nil, &forwardSetupError{err}
	}
	done := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		defer close(done)
		errCh <- fw.ForwardPorts()
	}()
	stopFn := sync.OnceFunc(func() { close(stop) })
	closeFn := sync.OnceFunc(func() {
		stopFn()
		<-done
	})
	timer.Reset(forwardTimeout)
	select {
	case <-ready:
		ports, err := fw.GetPorts()
		if err != nil || len(ports) == 0 {
			closeFn()
			if err == nil {
				err = errors.New("no ports reported")
			}
			return "", nil, fmt.Errorf("no forwarded port: %w", err)
		}
		return fmt.Sprintf("127.0.0.1:%d", ports[0].Local), closeFn, nil
	case err := <-errCh:
		return "", nil, earlyForwardError(err)
	case <-ctx.Done():
		stopFn()
		return "", nil, ctx.Err()
	case <-timer.C:
		stopFn()
		return "", nil, fmt.Errorf("port-forward not ready after %s", forwardTimeout)
	}
}

// earlyForwardError classifies a ForwardPorts exit before ready; a local listen failure is our setup, not the pod.
func earlyForwardError(err error) error {
	if err == nil {
		return errors.New("port-forward ended before it was ready")
	}
	if m := err.Error(); strings.Contains(m, "unable to listen on") || strings.Contains(m, "Listeners failed to create") {
		return &forwardSetupError{err}
	}
	return err
}

// closeLate closes a connection whose dial finished after the caller gave up.
func closeLate(ch <-chan dialResult) {
	if dr := <-ch; dr.conn != nil {
		dr.conn.Close()
	}
}
