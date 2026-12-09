package checks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"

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
	stdout, stderr, code, err := env.Exec.Exec(ctx, ns, ready[0].Name, e.Container, e.Command)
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
	default:
		res.Status, res.Message = StatusPass, "exec ok"
	}
	return res
}
