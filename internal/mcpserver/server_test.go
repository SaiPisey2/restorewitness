package mcpserver

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SaiPisey2/restorewitness/internal/evidence"
	"github.com/SaiPisey2/restorewitness/internal/report"
)

func f64(v float64) *float64 { return &v }

// mkRun writes a signed bundle dir named drill-stamp-id and returns its id.
func mkRun(t *testing.T, runs, drill string, started time.Time, verdict report.Verdict, priv []byte) string {
	t.Helper()
	id := drill + "-" + started.UTC().Format("20060102T150405Z") + "-abc123"
	dir := filepath.Join(runs, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r := report.Report{Schema: report.Schema, Drill: drill, RunID: "abc123", Verdict: verdict, StartedAt: started,
		Measured: report.Measured{RTOSeconds: f64(12.5)}}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if priv != nil {
		if err := evidence.Sign(dir, priv, started); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func TestListRunsOrder(t *testing.T) {
	runs := t.TempDir()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	old := mkRun(t, runs, "a", t0, report.Pass, nil)
	mid := mkRun(t, runs, "b", t0.Add(time.Hour), report.Fail, nil)
	newest := mkRun(t, runs, "c", t0.Add(2*time.Hour), report.Pass, nil)
	if err := os.MkdirAll(filepath.Join(runs, "empty-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runs, "stray.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ListRuns(runs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != newest || got[1].ID != mid || got[2].ID != old {
		t.Fatalf("order wrong: %+v", got)
	}
	if got[0].Drill != "c" || got[1].Verdict != "FAIL" || got[0].RTOSeconds == nil || *got[0].RTOSeconds != 12.5 || got[0].BackupAgeSeconds != nil {
		t.Fatalf("fields wrong: %+v", got)
	}
}

func TestGetRun(t *testing.T) {
	runs := t.TempDir()
	id := mkRun(t, runs, "a", time.Now().UTC(), report.Pass, nil)
	r, err := GetRun(runs, id)
	if err != nil {
		t.Fatal(err)
	}
	if r.Drill != "a" || r.Verdict != report.Pass {
		t.Fatalf("got %+v", r)
	}
	if _, err := GetRun(runs, "nope-1"); err == nil {
		t.Fatal("want error for missing run")
	}
}

func TestVerifyRun(t *testing.T) {
	runs := t.TempDir()
	priv, err := evidence.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fp := evidence.Fingerprint(priv.Public().(ed25519.PublicKey))
	id := mkRun(t, runs, "a", time.Now().UTC(), report.Pass, priv)

	res, err := VerifyRun(runs, id, "")
	if err != nil || !res.OK || res.KeyPinned || res.Fingerprint != fp {
		t.Fatalf("unpinned: %+v %v", res, err)
	}
	res, err = VerifyRun(runs, id, fp)
	if err != nil || !res.OK || !res.KeyPinned {
		t.Fatalf("pinned: %+v %v", res, err)
	}
	res, err = VerifyRun(runs, id, "SHA256:wrong")
	if err != nil || res.OK || len(res.Problems) == 0 {
		t.Fatalf("wrong pin: %+v %v", res, err)
	}
	if err := os.WriteFile(filepath.Join(runs, id, "report.json"), []byte(`{"tampered":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = VerifyRun(runs, id, "")
	if err != nil || res.OK {
		t.Fatalf("tampered: %+v %v", res, err)
	}
}

func TestRunIDTraversalRejected(t *testing.T) {
	runs := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "report.json"), []byte(`{"drill":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(runs, "link")); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", ".", "..", "../x", "a/b", `a\b`, "a b", "/etc", "link", "x\x00y"} {
		if _, err := GetRun(runs, id); err == nil || !strings.Contains(err.Error(), "invalid run id") {
			t.Errorf("GetRun(%q) err=%v", id, err)
		}
		if _, err := VerifyRun(runs, id, ""); err == nil || !strings.Contains(err.Error(), "invalid run id") {
			t.Errorf("VerifyRun(%q) err=%v", id, err)
		}
	}
}

func TestServerToolsListed(t *testing.T) {
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	srv := New(t.TempDir(), "test")
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range res.Tools {
		names[tool.Name] = true
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s not marked read-only", tool.Name)
		}
	}
	if len(res.Tools) != 3 || !names["list_runs"] || !names["get_run"] || !names["verify_run"] {
		t.Fatalf("tools: %v", names)
	}
}

func TestServerToolCalls(t *testing.T) {
	ctx := context.Background()
	runs := t.TempDir()
	priv, _ := evidence.GenerateKey()
	id := mkRun(t, runs, "a", time.Now().UTC(), report.Pass, priv)
	st, ct := mcp.NewInMemoryTransports()
	if _, err := New(runs, "test").Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	for name, args := range map[string]map[string]any{
		"list_runs":  {},
		"get_run":    {"id": id},
		"verify_run": {"id": id},
	} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", name, err, res)
		}
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_run", Arguments: map[string]any{"id": ".."}})
	if err != nil || !res.IsError {
		t.Fatalf("traversal should be a tool error: %v %+v", err, res)
	}
}

func TestGetRunVerified(t *testing.T) {
	ctx := context.Background()
	runs := t.TempDir()
	priv, _ := evidence.GenerateKey()
	good := mkRun(t, runs, "a", time.Now().UTC(), report.Pass, priv)
	bad := mkRun(t, runs, "b", time.Now().UTC(), report.Pass, priv)
	if err := os.WriteFile(filepath.Join(runs, bad, "report.json"), []byte(`{"drill":"b","verdict":"PASS"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	srv := New(runs, "test")
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "get_run" && !strings.Contains(tool.Description, "verify_run") {
			t.Errorf("get_run description lacks the trust note: %q", tool.Description)
		}
	}
	for id, want := range map[string]bool{good: true, bad: false} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_run", Arguments: map[string]any{"id": id}})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", id, err, res)
		}
		b, _ := json.Marshal(res.StructuredContent)
		var out struct {
			Verified *bool `json:"verified"`
			Report   struct {
				Drill string `json:"drill"`
			} `json:"report"`
		}
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		if out.Verified == nil || *out.Verified != want || out.Report.Drill == "" {
			t.Errorf("%s: got %s, want verified=%v", id, b, want)
		}
	}
}
