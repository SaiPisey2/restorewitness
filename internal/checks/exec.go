package checks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"

	corev1 "k8s.io/api/core/v1"

	"github.com/SaiPisey2/restorewitness/internal/config"
)

const (
	storeCap  = 4096
	truncated = "…[truncated]"
)

func capText(b []byte) string {
	if len(b) <= storeCap {
		return string(b)
	}
	return string(b[:storeCap]) + truncated
}

// defaultContainerAnnotation names the container kubectl exec uses when none is given.
const defaultContainerAnnotation = "kubectl.kubernetes.io/default-container"

// execContainer picks the container like kubectl: the given one, else the annotated default, else the first.
// The API server rejects exec without a container on a pod with more than one.
func execContainer(p *corev1.Pod, want string) string {
	if want != "" || len(p.Spec.Containers) == 0 {
		return want
	}
	if n := p.Annotations[defaultContainerAnnotation]; n != "" {
		for _, c := range p.Spec.Containers {
			if c.Name == n {
				return n
			}
		}
	}
	return p.Spec.Containers[0].Name
}

func runExec(ctx context.Context, env Env, e *config.Exec) Result {
	ns, err := env.sandboxNS(e.Namespace)
	if err != nil {
		return errResult("%v", err)
	}
	re, err := regexp.Compile(e.Expect.StdoutRegex)
	if err != nil {
		return errResult("stdoutRegex: %v", err)
	}
	ready, err := readyPods(ctx, env, ns, e.Selector)
	if err != nil {
		return errResult("list pods: %v", err)
	}
	if len(ready) == 0 {
		return Result{Status: StatusFail, Message: "no ready pod for selector " + e.Selector}
	}
	container := execContainer(&ready[0], e.Container)
	stdout, stderr, code, err := env.Exec.Exec(ctx, ns, ready[0].Name, container, e.Command)
	if err != nil {
		return errResult("exec in %s: %v", ready[0].Name, err)
	}
	sum := sha256.Sum256(stdout)
	res := Result{ExitCode: &code, StdoutSHA256: hex.EncodeToString(sum[:])}
	if !e.Redact {
		res.Stdout, res.Stderr = capText(stdout), capText(stderr)
	}
	switch {
	case code != e.Expect.ExitCode:
		res.Status, res.Message = StatusFail, fmt.Sprintf("exit code %d, want %d", code, e.Expect.ExitCode)
	case e.Expect.StdoutRegex != "" && !re.Match(stdout):
		res.Status, res.Message = StatusFail, fmt.Sprintf("stdout does not match %q", e.Expect.StdoutRegex)
	case e.Expect.StdoutRegex != "":
		res.Status, res.Message = StatusPass, fmt.Sprintf("exit %d, output matched", code)
	default:
		res.Status, res.Message = StatusPass, fmt.Sprintf("exit %d", code)
	}
	if container != "" {
		res.Message += " (container " + container + ")"
	}
	return res
}
