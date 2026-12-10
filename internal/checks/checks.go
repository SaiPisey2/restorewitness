// Package checks runs drill verification checks against a sandbox.
package checks

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/SaiPisey2/restorewitness/internal/config"
)

// Status is the outcome of a check.
type Status string

// Check outcomes.
const (
	StatusPass  Status = "pass"
	StatusFail  Status = "fail"
	StatusError Status = "error"
)

// Result is the outcome of one check attempt.
type Result struct {
	Status       Status
	Message      string
	Stdout       string
	StdoutSHA256 string
	Stderr       string
	ExitCode     *int
	HTTPStatus   *int
}

// Executor runs a command in a pod container.
type Executor interface {
	Exec(ctx context.Context, ns, pod, container string, cmd []string) (stdout, stderr []byte, exitCode int, err error)
}

// Forwarder opens a local port-forward to a pod port; closeFn must be called once to release it.
type Forwarder interface {
	Forward(ctx context.Context, ns, pod string, port int) (localAddr string, closeFn func(), err error)
}

// Env carries the clients and the source-to-sandbox namespace mapping.
type Env struct {
	Kube    kubernetes.Interface
	Dynamic dynamic.Interface
	Mapper  meta.RESTMapper
	Exec    Executor
	Forward Forwarder
	Mapping map[string]string
}

// Run executes one attempt of a check.
func Run(ctx context.Context, env Env, c config.Check) Result {
	switch c.Type() {
	case "podsReady":
		return runPodsReady(ctx, env, c.PodsReady)
	case "resourceExists":
		return runResourceExists(ctx, env, c.ResourceExists)
	case "exec":
		return runExec(ctx, env, c.Exec)
	case "http":
		return runHTTP(ctx, env, c.HTTP)
	}
	return errResult("check %q has no single valid type", c.Name)
}

func errResult(format string, a ...any) Result {
	return Result{Status: StatusError, Message: fmt.Sprintf(format, a...)}
}

// sandboxNS maps a source namespace to its sandbox; never falls back to the source.
func (e Env) sandboxNS(src string) (string, error) {
	ns, ok := e.Mapping[src]
	if !ok || ns == "" {
		return "", fmt.Errorf("namespace %q is not mapped to a sandbox", src)
	}
	return ns, nil
}
