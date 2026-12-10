package checks

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/SaiPisey2/restorewitness/internal/config"
)

const httpTimeout = 5 * time.Second

// isErrorClass reports whether a forward failure is a setup or permission problem rather than an unhealthy app.
func isErrorClass(err error) bool {
	var se *forwardSetupError
	return errors.As(err, &se) || apierrors.IsForbidden(err) || apierrors.IsInvalid(err)
}

func runHTTP(ctx context.Context, env Env, h *config.HTTP) Result {
	ns, err := env.sandboxNS(h.Namespace)
	if err != nil {
		return errResult("%v", err)
	}
	re, err := regexp.Compile(h.Expect.BodyRegex)
	if err != nil {
		return errResult("bodyRegex: %v", err)
	}
	if env.Forward == nil {
		return errResult("no port-forwarder configured")
	}
	ready, err := readyPods(ctx, env, ns, h.Selector)
	if err != nil {
		return errResult("list pods: %v", err)
	}
	if len(ready) == 0 {
		return Result{Status: StatusFail, Message: "no ready pod for selector " + h.Selector}
	}
	addr, closeFn, err := env.Forward.Forward(ctx, ns, ready[0].Name, h.Port)
	if err != nil {
		if isErrorClass(err) {
			return errResult("port-forward to %s: %v", ready[0].Name, err)
		}
		return Result{Status: StatusFail, Message: fmt.Sprintf("port-forward to %s: %v", ready[0].Name, err)}
	}
	defer closeFn()

	status, body, err := httpGet(ctx, h, addr)
	if err != nil {
		return Result{Status: StatusFail, Message: err.Error()}
	}
	sum := sha256.Sum256(body)
	res := Result{HTTPStatus: &status, StdoutSHA256: hex.EncodeToString(sum[:])}
	if !h.Redact {
		res.Stdout = capText(body)
	}
	switch {
	case status != h.Expect.Status:
		res.Status, res.Message = StatusFail, fmt.Sprintf("status %d, want %d", status, h.Expect.Status)
	case h.Expect.BodyRegex != "" && !re.Match(body):
		res.Status, res.Message = StatusFail, fmt.Sprintf("body does not match %q", h.Expect.BodyRegex)
	default:
		res.Status, res.Message = StatusPass, "http ok"
	}
	return res
}

// httpGet sends one GET to addr and returns the status and the body, read up to captureCap.
func httpGet(ctx context.Context, h *config.HTTP, addr string) (int, []byte, error) {
	client := &http.Client{
		Timeout: httpTimeout,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			// The forwarded address is 127.0.0.1, which never matches the pod certificate.
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	u := url.URL{Scheme: h.Scheme, Host: addr, Path: h.Path}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, nil, fmt.Errorf("build request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, nil, fmt.Errorf("GET %s: %w", h.Path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, captureCap))
	if err != nil {
		return 0, nil, fmt.Errorf("read body: %w", err)
	}
	return resp.StatusCode, body, nil
}
