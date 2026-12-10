package checks

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/transport/spdy"
)

// realDialErr dials a server that answers like an API server denying the upgrade.
func realDialErr(t *testing.T, code int, body string) error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	rt, up, err := spdy.RoundTripperFor(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(srv.URL + "/api/v1/namespaces/rw-x/pods/p/portforward")
	_, _, err = spdy.NewDialer(up, &http.Client{Transport: rt}, http.MethodPost, u).Dial("portforward.k8s.io")
	if err == nil {
		t.Fatal("expected a dial error")
	}
	return err
}

func TestDeniedDialClassification(t *testing.T) {
	status := `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"pods \"p\" is forbidden: nope","reason":"%s","code":%d}`
	rows := []struct {
		name string
		code int
		body string
		want bool
	}{
		{"forbidden status", 403, strings.NewReplacer("%s", "Forbidden", "%d", "403").Replace(status), true},
		{"invalid status", 422, strings.NewReplacer("%s", "Invalid", "%d", "422").Replace(status), true},
		{"unauthorized status", 401, strings.NewReplacer("%s", "Unauthorized", "%d", "401").Replace(status), true},
		{"plain text 403", 403, "Forbidden by proxy", true},
		{"server error", 500, "boom", false},
		{"not found status", 404, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"pod p not found","reason":"NotFound","code":404}`, false},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			if got := deniedDial(realDialErr(t, r.code, r.body)); got != r.want {
				t.Fatalf("deniedDial = %v, want %v", got, r.want)
			}
		})
	}
}

type fakeDialer struct {
	err     error
	release chan struct{}
}

func (f fakeDialer) Dial(...string) (httpstream.Connection, string, error) {
	if f.release != nil {
		<-f.release
	}
	return nil, "", f.err
}

func TestForwardViaDenialIsSetupError(t *testing.T) {
	_, _, err := forwardVia(context.Background(), fakeDialer{err: realDialErr(t, 403, "forbidden")}, 80)
	var se *forwardSetupError
	if !errors.As(err, &se) || !isErrorClass(err) {
		t.Fatalf("got %v", err)
	}
	_, _, err = forwardVia(context.Background(), fakeDialer{err: errors.New("connection reset")}, 80)
	if err == nil || isErrorClass(err) {
		t.Fatalf("plain dial failure must stay a fail: %v", err)
	}
}

func TestForwardViaHungDialReturns(t *testing.T) {
	old := forwardTimeout
	forwardTimeout = 50 * time.Millisecond
	defer func() { forwardTimeout = old }()
	release := make(chan struct{})
	defer close(release)

	start := time.Now()
	if _, _, err := forwardVia(context.Background(), fakeDialer{release: release}, 80); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("timeout path: err=%v after %s", err, time.Since(start))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start = time.Now()
	if _, _, err := forwardVia(ctx, fakeDialer{release: release}, 80); !errors.Is(err, context.Canceled) || time.Since(start) > 2*time.Second {
		t.Fatalf("ctx path: err=%v after %s", err, time.Since(start))
	}
}

func TestEarlyForwardErrorClassification(t *testing.T) {
	listen := errors.New("unable to listen on any of the requested ports: [{0 8080}]")
	if err := earlyForwardError(listen); !isErrorClass(err) {
		t.Fatalf("local listen failure must be an error: %v", err)
	}
	if err := earlyForwardError(errors.New("lost connection to pod")); isErrorClass(err) {
		t.Fatalf("other early failures must stay a fail: %v", err)
	}
	if err := earlyForwardError(nil); err == nil || isErrorClass(err) {
		t.Fatalf("nil must become a plain error: %v", err)
	}
}
