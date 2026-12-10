// Command restorewitness runs Velero restore drills and writes signed evidence.
package main

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime/debug"
	"strings"

	"github.com/spf13/cobra"
)

var version = "dev"

// resolveVersion falls back to the module version for go install builds without ldflags.
func resolveVersion(v string, read func() (*debug.BuildInfo, bool)) string {
	if v != "dev" {
		return v
	}
	if bi, ok := read(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return v
}

// exitError carries a process exit code out of a command.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

// commandName is the name shown in help: "kubectl <plugin>" when run as a kubectl plugin.
func commandName(argv0 string) string {
	base := argv0[strings.LastIndexAny(argv0, `/\`)+1:]
	base = strings.TrimSuffix(base, ".exe")
	if plugin, ok := strings.CutPrefix(base, "kubectl-"); ok && plugin != "" {
		return "kubectl " + strings.ReplaceAll(plugin, "_", "-")
	}
	return "restorewitness"
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "restorewitness",
		Annotations:   map[string]string{cobra.CommandDisplayNameAnnotation: commandName(os.Args[0])},
		Short:         "Run Velero restore drills and write signed evidence",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "restorewitness %s\n", version)
		},
	})
	root.AddCommand(newKeygenCmd(), newVerifyCmd(), newDrillCmd(), newSweepCmd(), newMCPCmd(), newInitCmd(), newReportCmd())
	return root
}

// exitCode maps a command error to a process exit code (3 for non-exitError).
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	return 3
}

func run(args []string, stdout, stderr io.Writer) int {
	root := newRootCmd()
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	err := root.Execute()
	var ee *exitError
	// an exitError without a message has already reported itself (e.g. a drill verdict line)
	if err != nil && !(errors.As(err, &ee) && ee.msg == "") {
		fmt.Fprintln(stderr, "error:", err)
	}
	return exitCode(err)
}

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	version = resolveVersion(version, debug.ReadBuildInfo)
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
