// Package mcpserver exposes the run history as a read-only MCP server.
package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SaiPisey2/restorewitness/internal/report"
)

type listIn struct{}

type listOut struct {
	Runs []RunSummary `json:"runs"`
}

type idIn struct {
	ID string `json:"id" jsonschema:"run id (the bundle directory name)"`
}

type getOut struct {
	Verified bool           `json:"verified" jsonschema:"bundle hashes and signature check out; the key is not pinned"`
	Report   *report.Report `json:"report"`
}

type verifyIn struct {
	ID                string `json:"id" jsonschema:"run id (the bundle directory name)"`
	ExpectFingerprint string `json:"expectFingerprint,omitempty" jsonschema:"pin the signing key, SHA256:..."`
}

type verifyOut struct {
	OK          bool     `json:"ok"`
	Fingerprint string   `json:"fingerprint"`
	KeyPinned   bool     `json:"keyPinned"`
	Problems    []string `json:"problems"`
}

// New builds the read-only MCP server over runsDir.
func New(runsDir, version string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "restorewitness", Version: version}, nil)
	ro := func(title string) *mcp.ToolAnnotations {
		f := false
		return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, DestructiveHint: &f, IdempotentHint: true, OpenWorldHint: &f}
	}
	mcp.AddTool(s, &mcp.Tool{Name: "list_runs", Description: "List restore drill runs, newest first", Annotations: ro("List runs")},
		func(context.Context, *mcp.CallToolRequest, listIn) (*mcp.CallToolResult, listOut, error) {
			runs, err := ListRuns(runsDir)
			return nil, listOut{Runs: runs}, err
		})
	mcp.AddTool(s, &mcp.Tool{Name: "get_run", Annotations: ro("Get run"),
		Description: "Get the full report of one run. verified checks the bundle against the key inside it, so the report " +
			"contents are only trustworthy when verify_run with a pinned expectFingerprint returns ok"},
		func(_ context.Context, _ *mcp.CallToolRequest, in idIn) (*mcp.CallToolResult, getOut, error) {
			r, err := GetRun(runsDir, in.ID)
			if err != nil {
				return nil, getOut{}, err
			}
			v, err := VerifyRun(runsDir, in.ID, "")
			return nil, getOut{Verified: err == nil && v.OK, Report: r}, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "verify_run", Description: "Verify the signed evidence bundle of one run", Annotations: ro("Verify run")},
		func(_ context.Context, _ *mcp.CallToolRequest, in verifyIn) (*mcp.CallToolResult, verifyOut, error) {
			res, err := VerifyRun(runsDir, in.ID, in.ExpectFingerprint)
			if err != nil {
				return nil, verifyOut{}, err
			}
			p := res.Problems
			if p == nil {
				p = []string{}
			}
			return nil, verifyOut{OK: res.OK, Fingerprint: res.Fingerprint, KeyPinned: res.KeyPinned, Problems: p}, nil
		})
	return s
}
