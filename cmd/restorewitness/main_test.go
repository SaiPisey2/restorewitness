package main

import (
	"bytes"
	"errors"
	"fmt"
	"runtime/debug"
	"testing"
)

func TestResolveVersion(t *testing.T) {
	info := func(v string) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) { return &debug.BuildInfo{Main: debug.Module{Version: v}}, true }
	}
	none := func() (*debug.BuildInfo, bool) { return nil, false }
	cases := []struct {
		name, in string
		read     func() (*debug.BuildInfo, bool)
		want     string
	}{
		{"ldflags wins", "v0.1.0", info("v9.9.9"), "v0.1.0"},
		{"go install", "dev", info("v0.1.0"), "v0.1.0"},
		{"local build", "dev", info("(devel)"), "dev"},
		{"empty module version", "dev", info(""), "dev"},
		{"no build info", "dev", none, "dev"},
	}
	for _, c := range cases {
		if got := resolveVersion(c.in, c.read); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestExitCode(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{nil, 0},
		{&exitError{code: 1}, 1},
		{&exitError{code: 2}, 2},
		{&exitError{code: 3}, 3},
		{fmt.Errorf("wrapped: %w", &exitError{code: 2}), 2},
		{errors.New("plain"), 3},
	}
	for _, c := range cases {
		if got := exitCode(c.err); got != c.want {
			t.Errorf("exitCode(%v) = %d, want %d", c.err, got, c.want)
		}
	}
}

func TestMCPRequiresRuns(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"mcp"}, &out, &errb); code != 3 {
		t.Fatalf("code=%d stderr=%s", code, errb.String())
	}
}

func TestCommandName(t *testing.T) {
	cases := map[string]string{
		"restorewitness":                    "restorewitness",
		"/usr/local/bin/restorewitness":     "restorewitness",
		"/k/bin/kubectl-restore_drill":      "kubectl restore-drill",
		"kubectl-restorewitness":            "kubectl restorewitness",
		`C:\krew\kubectl-restore_drill.exe`: "kubectl restore-drill",
		"":                                  "restorewitness",
	}
	for in, want := range cases {
		if got := commandName(in); got != want {
			t.Errorf("commandName(%q) = %q, want %q", in, got, want)
		}
	}
}
