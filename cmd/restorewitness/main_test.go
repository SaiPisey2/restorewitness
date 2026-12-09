package main

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
)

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
