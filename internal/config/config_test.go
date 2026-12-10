package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const validYAML = `apiVersion: restorewitness.dev/v1alpha1
kind: Drill
metadata:
  name: orders-db
spec:
  velero:
    backup:
      latestFrom:
        schedule: nightly
  namespaces: [orders]
  sandbox:
    keep: false
  restore:
    excludedResources: ["secrets"]
  objectives:
    rto: 15m
    rpo: 24h
  checks:
    - name: db-pod-ready
      podsReady: {namespace: orders, selector: "app=db"}
    - name: config-present
      resourceExists: {namespace: orders, apiVersion: v1, kind: ConfigMap, name: db-config}
    - name: rows-match
      exec:
        namespace: orders
        selector: "app=db"
        container: db
        command: ["sh","-c","wc -l < /data/rows.txt"]
        expect: {exitCode: 0, stdoutRegex: "^1000\\s*$"}
        redact: true
  compliance: ["SOC2:A1.3", "ISO27001:A.8.13"]
`

func TestParseValid(t *testing.T) {
	d, err := Parse([]byte(validYAML))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if d.Metadata.Name != "orders-db" {
		t.Errorf("name = %q", d.Metadata.Name)
	}
	if d.Spec.Velero.Namespace != "velero" {
		t.Errorf("velero ns default = %q", d.Spec.Velero.Namespace)
	}
	if d.Spec.Sandbox.Prefix != "rw-" || d.Spec.Sandbox.NetworkPolicy != "deny-all" {
		t.Errorf("sandbox defaults = %+v", d.Spec.Sandbox)
	}
	if d.Spec.Velero.Backup.LatestFrom == nil || d.Spec.Velero.Backup.LatestFrom.Schedule != "nightly" {
		t.Errorf("latestFrom = %+v", d.Spec.Velero.Backup.LatestFrom)
	}
	if d.Spec.Objectives.RTO.Duration != 15*time.Minute || d.Spec.Objectives.RPO.Duration != 24*time.Hour {
		t.Errorf("objectives = %+v", d.Spec.Objectives)
	}
	if got := d.Spec.Restore.ExcludedResources; len(got) != 1 || got[0] != "secrets" {
		t.Errorf("excludedResources = %v", got)
	}
	c := d.Spec.Checks
	if len(c) != 3 {
		t.Fatalf("checks = %d", len(c))
	}
	if c[0].PodsReady.Min != 1 {
		t.Errorf("podsReady.min default = %d", c[0].PodsReady.Min)
	}
	if c[0].Type() != "podsReady" || c[1].Type() != "resourceExists" || c[2].Type() != "exec" {
		t.Errorf("types = %s %s %s", c[0].Type(), c[1].Type(), c[2].Type())
	}
	e := c[2].Exec
	if e.Container != "db" || !e.Redact || e.Expect.StdoutRegex != `^1000\s*$` || len(e.Command) != 3 {
		t.Errorf("exec = %+v", e)
	}
	if len(d.Spec.Compliance) != 2 {
		t.Errorf("compliance = %v", d.Spec.Compliance)
	}
}

func TestUnknownFieldRejected(t *testing.T) {
	bad := strings.Replace(validYAML, "kind: Drill", "kind: Drill\nbogus: 1", 1)
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("expected error for unknown field")
	}
	bad = strings.Replace(validYAML, "keep: false", "keep: false\n    surprise: true", 1)
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("expected error for nested unknown field")
	}
}

func TestDurationRoundTrip(t *testing.T) {
	in := Duration{90 * time.Minute}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `"1h30m0s"` {
		t.Errorf("marshal = %s", b)
	}
	var out Duration
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out != in {
		t.Errorf("round trip = %v", out)
	}
	if err := json.Unmarshal([]byte(`"nope"`), &out); err == nil {
		t.Error("expected error for bad duration")
	}
	if err := json.Unmarshal([]byte(`15`), &out); err == nil {
		t.Error("expected error for non-string duration")
	}
}

func baseDrill() *Drill {
	d, err := Parse([]byte(validYAML))
	if err != nil {
		panic(err)
	}
	return d
}

// withHTTP appends a valid http check as checks[3] and returns it.
func withHTTP(d *Drill) *HTTP {
	h := &HTTP{Namespace: "orders", Selector: "app=web", Port: 8080, Path: "/", Scheme: "http", Expect: HTTPExpect{Status: 200}}
	d.Spec.Checks = append(d.Spec.Checks, Check{Name: "api", HTTP: h})
	return h
}

func TestValidate(t *testing.T) {
	long := strings.Repeat("a", 41)
	rows := []struct {
		name  string
		mut   func(d *Drill)
		field string
	}{
		{"apiVersion", func(d *Drill) { d.APIVersion = "v1" }, "apiVersion"},
		{"kind", func(d *Drill) { d.Kind = "Other" }, "kind"},
		{"name empty", func(d *Drill) { d.Metadata.Name = "" }, "metadata.name"},
		{"name not dns", func(d *Drill) { d.Metadata.Name = "Bad_Name" }, "metadata.name"},
		{"name too long", func(d *Drill) { d.Metadata.Name = long }, "metadata.name"},
		{"namespaces empty", func(d *Drill) { d.Spec.Namespaces = nil }, "spec.namespaces"},
		{"namespaces dup", func(d *Drill) { d.Spec.Namespaces = []string{"orders", "orders"} }, "spec.namespaces[1]"},
		{"namespaces invalid", func(d *Drill) { d.Spec.Namespaces = []string{"Orders!"} }, "spec.namespaces[0]"},
		{"backup neither", func(d *Drill) { d.Spec.Velero.Backup = BackupRef{} }, "spec.velero.backup"},
		{"backup both", func(d *Drill) { d.Spec.Velero.Backup.Name = "b1" }, "spec.velero.backup"},
		{"latestFrom neither", func(d *Drill) {
			d.Spec.Velero.Backup.LatestFrom = &LatestFrom{}
		}, "spec.velero.backup.latestFrom"},
		{"latestFrom both", func(d *Drill) {
			d.Spec.Velero.Backup.LatestFrom = &LatestFrom{Schedule: "s", IncludesNamespace: "orders"}
		}, "spec.velero.backup.latestFrom"},
		{"includesNamespace not in namespaces", func(d *Drill) {
			d.Spec.Velero.Backup.LatestFrom = &LatestFrom{IncludesNamespace: "other"}
		}, "spec.velero.backup.latestFrom.includesNamespace"},
		{"prefix bad chars", func(d *Drill) { d.Spec.Sandbox.Prefix = "RW-" }, "spec.sandbox.prefix"},
		{"prefix no dash", func(d *Drill) { d.Spec.Sandbox.Prefix = "rw" }, "spec.sandbox.prefix"},
		{"prefix too long", func(d *Drill) { d.Spec.Sandbox.Prefix = strings.Repeat("a", 20) + "-" }, "spec.sandbox.prefix"},
		{"networkPolicy", func(d *Drill) { d.Spec.Sandbox.NetworkPolicy = "allow" }, "spec.sandbox.networkPolicy"},
		{"rto zero", func(d *Drill) { d.Spec.Objectives.RTO = Duration{} }, "spec.objectives.rto"},
		{"rpo negative", func(d *Drill) { d.Spec.Objectives.RPO = Duration{-time.Second} }, "spec.objectives.rpo"},
		{"checks empty", func(d *Drill) { d.Spec.Checks = nil }, "spec.checks"},
		{"check name empty", func(d *Drill) { d.Spec.Checks[0].Name = "" }, "spec.checks[0].name"},
		{"check name dup", func(d *Drill) { d.Spec.Checks[1].Name = d.Spec.Checks[0].Name }, "spec.checks[1].name"},
		{"check no type", func(d *Drill) { d.Spec.Checks[0].PodsReady = nil }, "spec.checks[0]"},
		{"check two types", func(d *Drill) {
			d.Spec.Checks[0].ResourceExists = d.Spec.Checks[1].ResourceExists
		}, "spec.checks[0]"},
		{"podsReady ns not in namespaces", func(d *Drill) { d.Spec.Checks[0].PodsReady.Namespace = "x" }, "spec.checks[0].podsReady.namespace"},
		{"podsReady selector empty", func(d *Drill) { d.Spec.Checks[0].PodsReady.Selector = "" }, "spec.checks[0].podsReady.selector"},
		{"podsReady selector bad", func(d *Drill) { d.Spec.Checks[0].PodsReady.Selector = "app in (" }, "spec.checks[0].podsReady.selector"},
		{"podsReady min negative", func(d *Drill) { d.Spec.Checks[0].PodsReady.Min = -1 }, "spec.checks[0].podsReady.min"},
		{"resourceExists ns", func(d *Drill) { d.Spec.Checks[1].ResourceExists.Namespace = "x" }, "spec.checks[1].resourceExists.namespace"},
		{"resourceExists apiVersion", func(d *Drill) { d.Spec.Checks[1].ResourceExists.APIVersion = "" }, "spec.checks[1].resourceExists.apiVersion"},
		{"resourceExists kind", func(d *Drill) { d.Spec.Checks[1].ResourceExists.Kind = "" }, "spec.checks[1].resourceExists.kind"},
		{"resourceExists name", func(d *Drill) { d.Spec.Checks[1].ResourceExists.Name = "" }, "spec.checks[1].resourceExists.name"},
		{"exec ns", func(d *Drill) { d.Spec.Checks[2].Exec.Namespace = "x" }, "spec.checks[2].exec.namespace"},
		{"exec selector empty", func(d *Drill) { d.Spec.Checks[2].Exec.Selector = "" }, "spec.checks[2].exec.selector"},
		{"exec selector bad", func(d *Drill) { d.Spec.Checks[2].Exec.Selector = "a=b=c" }, "spec.checks[2].exec.selector"},
		{"exec command empty", func(d *Drill) { d.Spec.Checks[2].Exec.Command = nil }, "spec.checks[2].exec.command"},
		{"exec regex", func(d *Drill) { d.Spec.Checks[2].Exec.Expect.StdoutRegex = "(" }, "spec.checks[2].exec.expect.stdoutRegex"},
		{"http ns", func(d *Drill) { withHTTP(d).Namespace = "x" }, "spec.checks[3].http.namespace"},
		{"http selector empty", func(d *Drill) { withHTTP(d).Selector = "" }, "spec.checks[3].http.selector"},
		{"http selector bad", func(d *Drill) { withHTTP(d).Selector = "a=b=c" }, "spec.checks[3].http.selector"},
		{"http port zero", func(d *Drill) { withHTTP(d).Port = 0 }, "spec.checks[3].http.port"},
		{"http port too high", func(d *Drill) { withHTTP(d).Port = 65536 }, "spec.checks[3].http.port"},
		{"http scheme", func(d *Drill) { withHTTP(d).Scheme = "ftp" }, "spec.checks[3].http.scheme"},
		{"http path no slash", func(d *Drill) { withHTTP(d).Path = "healthz" }, "spec.checks[3].http.path"},
		{"http path query", func(d *Drill) { withHTTP(d).Path = "/healthz?full=1" }, "spec.checks[3].http.path"},
		{"http path fragment", func(d *Drill) { withHTTP(d).Path = "/healthz#x" }, "spec.checks[3].http.path"},
		{"http bad regex", func(d *Drill) { withHTTP(d).Expect.BodyRegex = "(" }, "spec.checks[3].http.expect.bodyRegex"},
		{"two types incl http", func(d *Drill) { withHTTP(d); d.Spec.Checks[3].Exec = d.Spec.Checks[2].Exec }, "spec.checks[3]"},
		{"excludedResources empty entry", func(d *Drill) { d.Spec.Restore.ExcludedResources = []string{"a", ""} }, "spec.restore.excludedResources[1]"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			d := baseDrill()
			r.mut(d)
			err := Validate(d)
			if err == nil {
				t.Fatal("expected error")
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("not a *ValidationError: %T %v", err, err)
			}
			if ve.Field != r.field {
				t.Errorf("Field = %q, want %q (msg %q)", ve.Field, r.field, ve.Msg)
			}
		})
	}
}

func TestValidateOK(t *testing.T) {
	if err := Validate(baseDrill()); err != nil {
		t.Fatal(err)
	}
	d := baseDrill()
	d.Spec.Velero.Backup = BackupRef{Name: "b1"}
	d.Spec.Velero.Backup.LatestFrom = nil
	if err := Validate(d); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRequiresExecCheck(t *testing.T) {
	d := baseDrill()
	d.Spec.Checks = d.Spec.Checks[:2]
	var ve *ValidationError
	if err := Validate(d); !errors.As(err, &ve) {
		t.Fatalf("err = %v", err)
	}
	if ve.Field != "spec.checks" || ve.Msg != "at least one exec check or http check with bodyRegex (data check) is required" {
		t.Errorf("got %q: %q", ve.Field, ve.Msg)
	}
}

func TestValidationErrorString(t *testing.T) {
	e := &ValidationError{Field: "spec.checks[2].exec.command", Msg: "must not be empty"}
	if e.Error() != "spec.checks[2].exec.command: must not be empty" {
		t.Error(e.Error())
	}
}

func TestParseReturnsValidationError(t *testing.T) {
	bad := strings.Replace(validYAML, "kind: Drill", "kind: Nope", 1)
	_, err := Parse([]byte(bad))
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "kind" {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadOK(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drill.yaml")
	if err := os.WriteFile(path, []byte(validYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if d.Metadata.Name != "orders-db" {
		t.Errorf("name = %q", d.Metadata.Name)
	}
}

func TestCheckTypeAmbiguous(t *testing.T) {
	if got := (Check{}).Type(); got != "" {
		t.Errorf("zero types: %q", got)
	}
	c := Check{PodsReady: &PodsReady{}, Exec: &Exec{}}
	if got := c.Type(); got != "" {
		t.Errorf("multiple types: %q", got)
	}
}

func TestLoad(t *testing.T) {
	if _, err := Load("/nonexistent/x.yaml"); err == nil {
		t.Fatal("expected error")
	}
}

func TestParseHTTPDefaults(t *testing.T) {
	y := strings.Replace(validYAML, "  compliance:", `    - name: api
      http: {namespace: orders, selector: "app=web", port: 8080}
  compliance:`, 1)
	d, err := Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	c := d.Spec.Checks[3]
	if c.Type() != "http" {
		t.Fatalf("type = %q", c.Type())
	}
	h := c.HTTP
	if h.Path != "/" || h.Scheme != "http" || h.Expect.Status != 200 || h.Redact {
		t.Errorf("http defaults = %+v", h)
	}
}

func TestParseHTTPExplicit(t *testing.T) {
	y := strings.Replace(validYAML, "  compliance:", `    - name: api
      http:
        namespace: orders
        selector: "app=web"
        port: 8443
        path: /healthz
        scheme: https
        expect: {status: 204, bodyRegex: "ok"}
        redact: true
  compliance:`, 1)
	d, err := Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	h := d.Spec.Checks[3].HTTP
	if h.Port != 8443 || h.Path != "/healthz" || h.Scheme != "https" || h.Expect.Status != 204 || h.Expect.BodyRegex != "ok" || !h.Redact {
		t.Errorf("http = %+v", h)
	}
}

func TestValidateHTTPIsDataCheck(t *testing.T) {
	d := baseDrill()
	d.Spec.Checks = d.Spec.Checks[:1]
	withHTTP(d).Expect.BodyRegex = "ok"
	if err := Validate(d); err != nil {
		t.Fatalf("podsReady + http with bodyRegex must pass the data rule: %v", err)
	}
	d = baseDrill()
	d.Spec.Checks = d.Spec.Checks[:1]
	withHTTP(d)
	var ve *ValidationError
	if err := Validate(d); !errors.As(err, &ve) || ve.Field != "spec.checks" || ve.Msg != "at least one exec check or http check with bodyRegex (data check) is required" {
		t.Fatalf("http without bodyRegex must fail the data rule: %v", err)
	}
	d = baseDrill()
	d.Spec.Checks = d.Spec.Checks[:1]
	if err := Validate(d); !errors.As(err, &ve) || ve.Field != "spec.checks" {
		t.Fatalf("podsReady only must fail the data rule: %v", err)
	}
}

func TestValidateHTTPPathQuery(t *testing.T) {
	d := baseDrill()
	withHTTP(d).Path = "/x?a=1"
	var ve *ValidationError
	if err := Validate(d); !errors.As(err, &ve) || ve.Msg != "query strings are not supported" {
		t.Fatalf("err %v", err)
	}
}
