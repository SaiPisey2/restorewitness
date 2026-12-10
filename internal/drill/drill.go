// Package drill runs a restore drill end to end and decides its verdict.
package drill

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/SaiPisey2/restorewitness/internal/checks"
	"github.com/SaiPisey2/restorewitness/internal/config"
	"github.com/SaiPisey2/restorewitness/internal/evidence"
	"github.com/SaiPisey2/restorewitness/internal/kube"
	"github.com/SaiPisey2/restorewitness/internal/metrics"
	"github.com/SaiPisey2/restorewitness/internal/notify"
	"github.com/SaiPisey2/restorewitness/internal/report"
	"github.com/SaiPisey2/restorewitness/internal/sandbox"
	"github.com/SaiPisey2/restorewitness/internal/velero"
)

const (
	defaultInterval     = 5 * time.Second
	defaultPollInterval = 2 * time.Second
	cleanupTimeout      = 2 * time.Minute
	pushTimeout         = 30 * time.Second
)

// cleanupWait bounds how long cleanup waits for a still-running Restore to stop writing into the sandbox.
var cleanupWait = 3 * time.Minute

// Deps are the cluster clients the drill uses.
type Deps struct {
	Kube    kubernetes.Interface
	Dynamic dynamic.Interface
	Mapper  meta.RESTMapper
	Exec    checks.Executor
	Forward checks.Forwarder
	Server  string
}

// Options are the run-time settings of one drill.
type Options struct {
	Out                             string
	Key                             ed25519.PrivateKey
	Ephemeral                       bool
	Timeout, Interval, PollInterval time.Duration
	AllowPartial, DryRun            bool
	Pushgateway                     string
	Notify                          notify.Config
	Version                         string
	Stdout                          io.Writer
	Logger                          *slog.Logger
}

type runner struct {
	d       *config.Drill
	deps    Deps
	opt     Options
	timeout time.Duration
	r       *report.Report
	in      DecisionInput

	mapping        map[string]string
	restore        *unstructured.Unstructured
	restoreCreated bool
}

// Run executes the drill and writes the signed bundle; the returned error means no bundle could be written.
func Run(ctx context.Context, d *config.Drill, deps Deps, opt Options) (*report.Report, string, error) {
	if d == nil {
		return nil, "", errors.New("drill is nil")
	}
	if err := config.Validate(d); err != nil {
		return nil, "", err
	}
	if !opt.DryRun && len(opt.Key) != ed25519.PrivateKeySize {
		return nil, "", errors.New("a signing key is required")
	}
	if opt.Interval <= 0 {
		opt.Interval = defaultInterval
	}
	if opt.PollInterval <= 0 {
		opt.PollInterval = defaultPollInterval
	}
	if opt.Stdout == nil {
		opt.Stdout = io.Discard
	}
	if opt.Logger == nil {
		opt.Logger = slog.Default()
	}

	s := &runner{d: d, deps: deps, opt: opt, timeout: max(opt.Timeout, d.Spec.Objectives.RTO.Duration)}
	s.r = &report.Report{
		Schema:      report.Schema,
		Drill:       d.Metadata.Name,
		RunID:       sandbox.NewRunID(),
		ToolVersion: opt.Version,
		Cluster:     report.Cluster{Server: deps.Server},
		Objectives: report.Objectives{
			RTOSeconds: d.Spec.Objectives.RTO.Seconds(),
			RPOSeconds: d.Spec.Objectives.RPO.Seconds(),
		},
		Compliance:   slices.Clone(d.Spec.Compliance),
		StartedAt:    time.Now().UTC(),
		EphemeralKey: opt.Ephemeral,
	}
	for _, c := range d.Spec.Checks {
		s.r.Checks = append(s.r.Checks, report.CheckResult{Name: c.Name, Type: c.Type(), Status: "skipped", Message: "not run"})
	}
	s.in = DecisionInput{
		AllowPartial: opt.AllowPartial,
		RTOObjective: d.Spec.Objectives.RTO.Duration,
		RPOObjective: d.Spec.Objectives.RPO.Duration,
	}

	if opt.DryRun {
		return s.dryRun(ctx)
	}

	s.execute(ctx)
	s.in.Checks = s.r.Checks
	s.r.Verdict, s.r.Reasons = Decide(s.in)
	s.r.FinishedAt = time.Now().UTC()
	opt.Logger.Info("drill finished", "drill", s.r.Drill, "run", s.r.RunID, "verdict", s.r.Verdict)

	if opt.Pushgateway != "" {
		s.push()
	}
	s.r.Fingerprint = evidence.Fingerprint(opt.Key.Public().(ed25519.PublicKey))
	dir, err := report.WriteBundle(opt.Out, s.r, opt.Key, time.Now())
	if err != nil {
		err = fmt.Errorf("write bundle: %w", err)
		s.r.Verdict = report.Error
		s.r.Reasons = append(s.r.Reasons, err.Error())
		opt.Logger.Error(err.Error(), "drill", s.r.Drill, "run", s.r.RunID)
		if opt.Pushgateway != "" {
			s.push() // replace the pushed pre-failure verdict
		}
		if opt.Notify.Enabled() {
			s.notify("")
		}
		return s.r, "", err
	}
	if opt.Notify.Enabled() {
		s.notify(dir)
	}
	return s.r, dir, nil
}

func (s *runner) warn(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	s.opt.Logger.Warn(msg, "drill", s.r.Drill, "run", s.r.RunID)
	s.r.Warnings = append(s.r.Warnings, msg)
}

func (s *runner) fatal(err error) { s.in.Fatal = err.Error() }

// skipChecks marks every check that has not run with why.
func (s *runner) skipChecks(why string) {
	for i := range s.r.Checks {
		if s.r.Checks[i].Status == "skipped" {
			s.r.Checks[i].Message = "not run: " + why
		}
	}
}

// prepare does every read-only step: backup resolution, sandbox naming, safety gate and restore spec.
func (s *runner) prepare(ctx context.Context) error {
	sp := &s.d.Spec
	if id, err := kube.ClusterID(ctx, s.deps.Kube); err != nil {
		s.warn("cluster id: %v", err)
	} else {
		s.r.Cluster.ID = id
	}

	b, err := velero.ResolveBackup(ctx, s.deps.Dynamic, sp.Velero.Namespace, sp.Velero.Backup)
	if err != nil {
		return err
	}
	completion := b.Completion.UTC()
	s.r.Backup = report.Backup{Name: b.Name, Phase: b.Phase, CompletionTimestamp: &completion}
	age := s.r.StartedAt.Sub(completion)
	ageSecs := age.Seconds()
	s.r.Measured.BackupAgeSeconds = &ageSecs
	s.in.BackupAge = age
	if err := velero.CoversNamespaces(b, sp.Namespaces); err != nil {
		return err
	}

	mapping, err := sandbox.Names(sp.Sandbox.Prefix, sp.Namespaces, s.r.RunID)
	if err != nil {
		return err
	}
	if err := sandbox.Gate(ctx, s.deps.Kube, sp.Sandbox.Prefix, mapping); err != nil {
		return err
	}
	s.mapping = mapping
	s.r.SandboxNamespaces = mapping

	name := velero.RestoreName(s.r.Drill, s.r.RunID)
	s.r.Restore.Name = name
	u, err := velero.BuildRestore(name, sp.Velero.Namespace, b.Name, mapping, sandbox.Labels(s.r.Drill, s.r.RunID), sp.Restore.ExcludedResources)
	if err != nil {
		return err
	}
	s.restore = u
	return nil
}

func (s *runner) dryRun(ctx context.Context) (*report.Report, string, error) {
	if err := s.prepare(ctx); err != nil {
		s.fatal(err)
		s.r.Verdict, s.r.Reasons = Decide(s.in)
		s.r.FinishedAt = time.Now().UTC()
		return s.r, "", nil
	}
	w := s.opt.Stdout
	sp := &s.d.Spec
	fmt.Fprintf(w, "plan: drill %s run %s (dry run, nothing created)\n", s.r.Drill, s.r.RunID)
	fmt.Fprintf(w, "backup: %s completed %s age %s\n", s.r.Backup.Name,
		s.r.Backup.CompletionTimestamp.Format(time.RFC3339), s.in.BackupAge.Round(time.Second))
	srcs := slices.Sorted(maps.Keys(s.mapping))
	for _, src := range srcs {
		fmt.Fprintf(w, "sandbox: %s -> %s\n", src, s.mapping[src])
	}
	fmt.Fprintf(w, "networkPolicy: %s\n", sp.Sandbox.NetworkPolicy)
	fmt.Fprintf(w, "restore: %s/%s\n", sp.Velero.Namespace, s.r.Restore.Name)
	excluded, _, _ := unstructured.NestedStringSlice(s.restore.Object, "spec", "excludedResources")
	fmt.Fprintf(w, "excludedResources: %s\n", strings.Join(excluded, ", "))
	fmt.Fprintf(w, "objectives: rto %s rpo %s; timeout %s\n", sp.Objectives.RTO.Duration, sp.Objectives.RPO.Duration, s.timeout)
	for _, c := range sp.Checks {
		fmt.Fprintf(w, "check: %s (%s)\n", c.Name, c.Type())
	}
	s.r.FinishedAt = time.Now().UTC()
	return s.r, "", nil
}

// execute runs the cluster-writing part of the drill; cleanup is deferred once a write may have happened.
func (s *runner) execute(ctx context.Context) {
	if err := s.prepare(ctx); err != nil {
		s.fatal(err)
		s.skipChecks("drill error")
		return
	}
	defer s.cleanup()

	sp := &s.d.Spec
	if err := sandbox.Create(ctx, s.deps.Kube, s.mapping, s.r.Drill, s.r.RunID, sp.Sandbox.NetworkPolicy == "deny-all"); err != nil {
		s.fatal(err)
		s.skipChecks("drill error")
		return
	}

	if err := velero.CreateRestore(ctx, s.deps.Dynamic, s.restore); err != nil {
		// a failed create left nothing of ours; an AlreadyExists Restore is not ours to touch
		s.fatal(err)
		s.skipChecks("drill error")
		return
	}
	s.restoreCreated = true
	start := time.Now() // keeps the monotonic reading for RTO maths
	startUTC := start.UTC()
	s.r.Restore.StartedAt = &startUTC
	s.opt.Logger.Info("restore created", "restore", s.r.Restore.Name, "sandboxes", s.mapping)

	deadline := start.Add(s.timeout)
	dctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	st, err := velero.WaitRestore(dctx, s.deps.Dynamic, sp.Velero.Namespace, s.r.Restore.Name, s.opt.PollInterval)
	s.r.Restore.Phase, s.r.Restore.Warnings, s.r.Restore.Errors = st.Phase, st.Warnings, st.Errors
	s.in.RestorePhase = st.Phase
	switch {
	case ctx.Err() != nil:
		s.fatal(fmt.Errorf("drill interrupted: %w", ctx.Err()))
		s.skipChecks("drill interrupted")
		return
	case errors.Is(err, context.DeadlineExceeded):
		s.in.RestoreTimedOut = true
		s.skipChecks("restore did not finish before timeout")
		return
	case err != nil:
		s.fatal(err)
		s.skipChecks("drill error")
		return
	}
	finished := time.Now().UTC()
	s.r.Restore.FinishedAt = &finished
	s.opt.Logger.Info("restore finished", "restore", s.r.Restore.Name, "phase", st.Phase)

	switch st.Phase {
	case "Failed", "FailedValidation":
		s.skipChecks("restore phase " + st.Phase)
		return
	case "PartiallyFailed":
		s.warn("restore partially failed: %d errors, %d warnings", st.Errors, st.Warnings)
	}
	s.runChecks(ctx, dctx, start, deadline)
}

func (s *runner) runChecks(ctx, dctx context.Context, start, deadline time.Time) {
	env := checks.Env{Kube: s.deps.Kube, Dynamic: s.deps.Dynamic, Mapper: s.deps.Mapper, Exec: s.deps.Exec, Forward: s.deps.Forward, Mapping: s.mapping}
	all := true
	var lastPass time.Time
	for i, c := range s.d.Spec.Checks {
		if dctx.Err() != nil || !time.Now().Before(deadline) {
			all = false
			s.r.Checks[i].Message = "not run: deadline reached"
			continue
		}
		t0 := time.Now()
		res, attempts := checks.RunWithRetry(dctx, env, c, deadline, s.opt.Interval)
		s.r.Checks[i] = report.CheckResult{
			Name:            c.Name,
			Type:            c.Type(),
			Status:          string(res.Status),
			Message:         res.Message,
			Stdout:          res.Stdout,
			StdoutSHA256:    res.StdoutSHA256,
			Stderr:          res.Stderr,
			ExitCode:        res.ExitCode,
			HTTPStatus:      res.HTTPStatus,
			Attempts:        attempts,
			DurationSeconds: time.Since(t0).Seconds(),
		}
		if res.Status == checks.StatusPass {
			lastPass = time.Now()
		} else {
			all = false
		}
	}
	if ctx.Err() != nil {
		s.fatal(fmt.Errorf("drill interrupted: %w", ctx.Err()))
		return
	}
	if all {
		rto := lastPass.Sub(start)
		secs := rto.Seconds()
		s.in.RTO = &rto
		s.r.Measured.RTOSeconds = &secs
	}
}

// cleanup waits for a running Restore to stop, then removes this run's sandboxes and the Restore; failures become warnings.
func (s *runner) cleanup() {
	sp := &s.d.Spec
	if sp.Sandbox.Keep {
		s.warn("sandbox kept (spec.sandbox.keep): namespaces %v, restore %s/%s", s.mapping, sp.Velero.Namespace, s.r.Restore.Name)
		return
	}
	// Deleting the Restore CR does not stop Velero, which would recreate the namespace without our labels.
	if s.restoreCreated && !velero.IsTerminal(s.r.Restore.Phase) {
		wctx, cancel := context.WithTimeout(context.Background(), cleanupWait)
		_, err := velero.GetRestore(wctx, s.deps.Dynamic, sp.Velero.Namespace, s.r.Restore.Name)
		if !apierrors.IsNotFound(err) {
			st, err := velero.WaitRestore(wctx, s.deps.Dynamic, sp.Velero.Namespace, s.r.Restore.Name, s.opt.PollInterval)
			if err != nil || !velero.IsTerminal(st.Phase) {
				s.warn("restore %s still running at cleanup; sandbox may be recreated", s.r.Restore.Name)
			}
		}
		cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	for _, err := range sandbox.Cleanup(ctx, s.deps.Kube, s.mapping, s.r.RunID) {
		s.warn("cleanup: %v", err)
	}
	if s.restoreCreated {
		if err := velero.DeleteRestore(ctx, s.deps.Dynamic, sp.Velero.Namespace, s.r.Restore.Name); err != nil {
			s.warn("cleanup: %v", err)
		}
	}
}

// notify runs after the bundle is written, so failures only reach the log; the errors carry the URL host only.
func (s *runner) notify(dir string) {
	for _, err := range notify.Send(context.Background(), nil, s.opt.Notify, s.r, dir) {
		s.opt.Logger.Warn(err.Error(), "drill", s.r.Drill, "run", s.r.RunID)
	}
}

func (s *runner) push() {
	body := metrics.Render(report.MetricsInput(s.r))
	ctx, cancel := context.WithTimeout(context.Background(), pushTimeout)
	defer cancel()
	if err := metrics.Push(ctx, &http.Client{Timeout: pushTimeout}, s.opt.Pushgateway, s.r.Drill, body); err != nil {
		s.warn("push to pushgateway: %v", err)
	}
}
