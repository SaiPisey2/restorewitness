package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SaiPisey2/restorewitness/internal/evidence"
)

func runCLI(args ...string) (string, string, error) {
	root := newRootCmd()
	var out, errb bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errb)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), errb.String(), err
}

func TestKeygenAndVerifyCLI(t *testing.T) {
	d := t.TempDir()
	prefix := filepath.Join(d, "rw")
	out, _, err := runCLI("keygen", "--out", prefix)
	if err != nil || !strings.HasPrefix(out, "SHA256:") {
		t.Fatalf("keygen: %q %v", out, err)
	}
	if _, _, err := runCLI("keygen", "--out", prefix); exitCode(err) != 3 {
		t.Fatalf("overwrite should be usage error, got %v", err)
	}
	priv, _ := evidence.LoadPrivateKey(prefix + ".key")
	bundle := filepath.Join(d, "b")
	os.Mkdir(bundle, 0o755)
	os.WriteFile(filepath.Join(bundle, "report.json"), []byte("{}"), 0o644)
	if err := evidence.Sign(bundle, priv, time.Now()); err != nil {
		t.Fatal(err)
	}
	fp := strings.TrimSpace(out)

	out, errs, err := runCLI("verify", bundle)
	if err != nil || out != "OK "+fp+"\n" || !strings.Contains(errs, "key is self-asserted; pin it with --expect") {
		t.Fatalf("unpinned: %q %q %v", out, errs, err)
	}
	out, errs, err = runCLI("verify", bundle, "--expect", fp)
	if err != nil || out != "OK "+fp+"\n" || errs != "" {
		t.Fatalf("pinned: %q %q %v", out, errs, err)
	}
	if _, _, err = runCLI("verify", bundle, "--pub", prefix+".pub"); err != nil {
		t.Fatalf("pub: %v", err)
	}

	os.WriteFile(filepath.Join(bundle, "report.json"), []byte("x"), 0o644)
	out, _, err = runCLI("verify", bundle)
	if exitCode(err) != 1 || !strings.Contains(out, "hash mismatch: report.json") {
		t.Fatalf("tamper: %q %v", out, err)
	}
	if _, _, err = runCLI("verify", filepath.Join(d, "nope")); exitCode(err) != 3 {
		t.Fatalf("missing dir: %v", err)
	}
	if _, _, err = runCLI("verify"); exitCode(err) != 3 {
		t.Fatalf("no args: %v", err)
	}
	if _, _, err = runCLI("verify", bundle, "--pub", filepath.Join(d, "nope.pub")); exitCode(err) != 3 {
		t.Fatalf("bad pub: %v", err)
	}

	if _, _, err = runCLI("verify", bundle, "--expect", ""); exitCode(err) != 3 {
		t.Fatalf("empty expect: %v", err)
	}
	if _, _, err = runCLI("verify", bundle, "--pub", ""); exitCode(err) != 3 {
		t.Fatalf("empty pub: %v", err)
	}
}

func TestVerifyExpectPubDisagree(t *testing.T) {
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, "b")
	fpA, _, err := runCLI("keygen", "--out", a)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI("keygen", "--out", b); err != nil {
		t.Fatal(err)
	}
	priv, _ := evidence.LoadPrivateKey(a + ".key")
	bundle := filepath.Join(d, "bundle")
	if err := os.Mkdir(bundle, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "report.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := evidence.Sign(bundle, priv, time.Now()); err != nil {
		t.Fatal(err)
	}
	fp := strings.TrimSpace(fpA)
	_, _, err = runCLI("verify", bundle, "--expect", fp, "--pub", b+".pub")
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 3 || !strings.Contains(ee.msg, "--expect and --pub disagree") {
		t.Fatalf("disagree: %v", err)
	}
	if _, _, err = runCLI("verify", bundle, "--expect", fp, "--pub", a+".pub"); err != nil {
		t.Fatalf("agree: %v", err)
	}
}
