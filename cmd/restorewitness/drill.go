package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/SaiPisey2/restorewitness/internal/checks"
	"github.com/SaiPisey2/restorewitness/internal/config"
	"github.com/SaiPisey2/restorewitness/internal/drill"
	"github.com/SaiPisey2/restorewitness/internal/evidence"
	"github.com/SaiPisey2/restorewitness/internal/kube"
	"github.com/SaiPisey2/restorewitness/internal/notify"
	"github.com/SaiPisey2/restorewitness/internal/report"
)

// drillDeps builds cluster clients; tests replace it with fakes.
var drillDeps = func(kubeconfig, kctx string) (drill.Deps, error) {
	c, err := kube.New(kubeconfig, kctx)
	if err != nil {
		return drill.Deps{}, err
	}
	return drill.Deps{
		Kube:    c.Kube,
		Dynamic: c.Dynamic,
		Mapper:  c.Mapper,
		Exec:    checks.NewSPDYExecutor(c.Config, c.Kube),
		Forward: checks.NewSPDYForwarder(c.Config, c.Kube),
		Server:  c.Config.Host,
	}, nil
}

func fmtSeconds(v *float64, round time.Duration) string {
	if v == nil {
		return "n/a"
	}
	return time.Duration(*v * float64(time.Second)).Round(round).String()
}

func newDrillCmd() *cobra.Command {
	var (
		kubeconfig, kctx, out, keyPath, pushgateway string
		notifyWebhook, notifySlack, notifyOn        string
		files                                       []string
		timeout, interval                           time.Duration
		allowPartial, dryRun                        bool
	)
	cmd := &cobra.Command{
		Use:   "drill -f DRILL.yaml [-f ...]",
		Short: "Restore a Velero backup into a sandbox, check it, and write signed evidence",
		Long: `Restore a Velero backup into sandbox namespaces, run the drill's checks, measure RTO and
backup age, and write a signed evidence bundle.

Ctrl-C (SIGINT/SIGTERM) stops the drill and records an ERROR, but cleanup still runs: it waits
up to 3m for a running Restore to finish, then deletes the sandbox namespaces and the Restore.
A second Ctrl-C does not abort cleanup; leftovers from a killed process are removed by "sweep".

-f may be repeated and may name a directory (its *.yaml and *.yml files, sorted by name). All
drills are validated before any cluster call. They run one after another; the exit code is the
worst of them. After Ctrl-C the remaining drills are printed as "NOT RUN <drill>" and the exit
code is 2.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(files) == 0 {
				return &exitError{code: 3, msg: "-f/--file is required"}
			}
			if interval <= 0 {
				return &exitError{code: 3, msg: "--interval must be greater than 0"}
			}
			if timeout < 0 {
				return &exitError{code: 3, msg: "--timeout must not be negative"}
			}
			if notifyOn != "fail" && notifyOn != "always" {
				return &exitError{code: 3, msg: "--notify-on must be fail or always"}
			}
			// flags win over the environment; the URLs are secrets, so they stay out of help and logs
			if notifyWebhook == "" {
				notifyWebhook = os.Getenv("RESTOREWITNESS_NOTIFY_WEBHOOK")
			}
			if notifySlack == "" {
				notifySlack = os.Getenv("RESTOREWITNESS_NOTIFY_SLACK")
			}
			drills, err := loadDrills(files)
			if err != nil {
				return &exitError{code: 3, msg: err.Error()}
			}
			var key ed25519.PrivateKey
			ephemeral := false
			if keyPath != "" {
				if key, err = evidence.LoadPrivateKey(keyPath); err != nil {
					return &exitError{code: 3, msg: err.Error()}
				}
			} else if !dryRun {
				if key, err = evidence.GenerateKey(); err != nil {
					return &exitError{code: 2, msg: err.Error()}
				}
				ephemeral = true
				fmt.Fprintf(cmd.ErrOrStderr(), "no --key given: signing with an ephemeral key %s; the bundle is self-asserted\n",
					evidence.Fingerprint(key.Public().(ed25519.PublicKey)))
			}
			deps, err := drillDeps(kubeconfig, kctx)
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			opts := drill.Options{
				Out: out, Key: key, Ephemeral: ephemeral, Timeout: timeout, Interval: interval,
				AllowPartial: allowPartial, DryRun: dryRun, Pushgateway: pushgateway,
				Notify:  notify.Config{Webhook: notifyWebhook, Slack: notifySlack, On: notifyOn},
				Version: version, Stdout: cmd.OutOrStdout(),
				Logger: slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil)),
			}
			multi := len(drills) > 1
			codes := make([]int, 0, len(drills))
			for _, d := range drills {
				// a cancelled context stops the run before the next drill starts
				if ctx.Err() != nil {
					fmt.Fprintf(cmd.OutOrStdout(), "NOT RUN %s\n", d.Metadata.Name)
					codes = append(codes, 2)
					continue
				}
				code, msg := runOne(ctx, cmd, d, deps, opts)
				codes = append(codes, code)
				if msg == "" {
					continue
				}
				if !multi {
					return &exitError{code: code, msg: msg}
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "error: %s: %s\n", d.Metadata.Name, msg)
			}
			if code := worstExitCode(codes); code != 0 {
				return &exitError{code: code}
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringArrayVarP(&files, "file", "f", nil, "drill file (YAML) or directory of *.yaml/*.yml; repeatable")
	f.StringVar(&kubeconfig, "kubeconfig", "", "path to kubeconfig")
	f.StringVar(&kctx, "context", "", "kubeconfig context")
	f.StringVar(&out, "out", "runs", "directory for evidence bundles")
	f.StringVar(&keyPath, "key", "", "ed25519 signing key (PEM PKCS#8); ephemeral if unset")
	f.DurationVar(&timeout, "timeout", 30*time.Minute, "hard limit from restore start (raised to the RTO objective if lower)")
	f.DurationVar(&interval, "interval", 5*time.Second, "retry interval for failing checks")
	f.BoolVar(&allowPartial, "allow-partial", false, "allow PASS when the restore is PartiallyFailed")
	f.StringVar(&pushgateway, "pushgateway", "", "Pushgateway base URL")
	f.StringVar(&notifyWebhook, "notify-webhook", "", "POST the result as JSON to this URL (env RESTOREWITNESS_NOTIFY_WEBHOOK)")
	f.StringVar(&notifySlack, "notify-slack", "", "post a Slack message to this incoming-webhook URL (env RESTOREWITNESS_NOTIFY_SLACK)")
	f.StringVar(&notifyOn, "notify-on", "fail", "when to notify: fail (FAIL or ERROR) or always; never sent with --dry-run")
	f.BoolVar(&dryRun, "dry-run", false, "resolve the backup and print the plan without writing anything")
	return cmd
}

// worstExitCode returns the highest code: 2 (error) beats 1 (fail) beats 0.
func worstExitCode(codes []int) int {
	w := 0
	for _, c := range codes {
		w = max(w, c)
	}
	return w
}

// loadDrills expands directories, loads and validates every drill, and requires unique names.
func loadDrills(paths []string) ([]*config.Drill, error) {
	var files []string
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil || !st.IsDir() {
			files = append(files, p)
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, err
		}
		n := 0
		for _, e := range entries {
			if ext := filepath.Ext(e.Name()); !e.IsDir() && (ext == ".yaml" || ext == ".yml") {
				files = append(files, filepath.Join(p, e.Name()))
				n++
			}
		}
		if n == 0 {
			return nil, fmt.Errorf("no drill files in %s", p)
		}
	}
	seen := map[string]bool{}
	drills := make([]*config.Drill, 0, len(files))
	for _, f := range files {
		d, err := config.Load(f)
		if err != nil {
			if len(files) > 1 {
				return nil, fmt.Errorf("%s: %w", f, err)
			}
			return nil, err
		}
		if seen[d.Metadata.Name] {
			return nil, fmt.Errorf("duplicate drill name %s in %s", d.Metadata.Name, f)
		}
		seen[d.Metadata.Name] = true
		drills = append(drills, d)
	}
	return drills, nil
}

// runOne runs a single drill, prints its verdict line and returns the exit code and any error message.
func runOne(ctx context.Context, cmd *cobra.Command, d *config.Drill, deps drill.Deps, opts drill.Options) (int, string) {
	r, dir, err := drill.Run(ctx, d, deps, opts)
	if r == nil {
		var ve *config.ValidationError
		if errors.As(err, &ve) {
			return 3, err.Error()
		}
		return 2, err.Error()
	}
	stderr := cmd.ErrOrStderr()
	for _, w := range r.Warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	for _, reason := range r.Reasons {
		fmt.Fprintln(stderr, "reason:", reason)
	}
	if opts.DryRun {
		if r.Verdict == report.Error {
			fmt.Fprintf(cmd.OutOrStdout(), "ERROR %s dry-run\n", r.Drill)
			return 2, ""
		}
		return 0, ""
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s %s rto=%s backupAge=%s bundle=%s\n", r.Verdict, r.Drill,
		fmtSeconds(r.Measured.RTOSeconds, time.Millisecond), fmtSeconds(r.Measured.BackupAgeSeconds, time.Second), dir)
	if err != nil {
		return 2, "" // the reason line and the verdict line already report it
	}
	return drill.ExitCode(r.Verdict), ""
}
