package main

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/SaiPisey2/restorewitness/internal/kube"
	"github.com/SaiPisey2/restorewitness/internal/sandbox"
)

// sweepClients builds cluster clients; tests replace it with fakes.
var sweepClients = func(kubeconfig, kctx string) (kubernetes.Interface, dynamic.Interface, error) {
	c, err := kube.New(kubeconfig, kctx)
	if err != nil {
		return nil, nil, err
	}
	return c.Kube, c.Dynamic, nil
}

func newSweepCmd() *cobra.Command {
	var (
		kubeconfig, kctx, veleroNS string
		olderThan                  time.Duration
		dryRun                     bool
	)
	cmd := &cobra.Command{
		Use:   "sweep",
		Short: "Delete sandbox namespaces and Restores left behind by crashed drills",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if olderThan <= 0 {
				return &exitError{code: 3, msg: "--older-than must be greater than 0"}
			}
			if veleroNS == "" {
				return &exitError{code: 3, msg: "--velero-namespace must not be empty"}
			}
			k, dyn, err := sweepClients(kubeconfig, kctx)
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			res, err := sandbox.Sweep(cmd.Context(), k, dyn, veleroNS, olderThan, time.Now(), dryRun)
			verb := "deleted"
			if dryRun {
				verb = "would delete"
			}
			w := cmd.OutOrStdout()
			for _, n := range res.Namespaces {
				fmt.Fprintf(w, "%s namespace %s\n", verb, n)
			}
			for _, r := range res.Restores {
				fmt.Fprintf(w, "%s restore %s/%s\n", verb, veleroNS, r)
			}
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.DurationVar(&olderThan, "older-than", 6*time.Hour, "only remove sandboxes and Restores older than this")
	f.StringVar(&veleroNS, "velero-namespace", "velero", "namespace holding Velero Restores")
	f.BoolVar(&dryRun, "dry-run", false, "print what would be deleted without deleting")
	f.StringVar(&kubeconfig, "kubeconfig", "", "path to kubeconfig")
	f.StringVar(&kctx, "context", "", "kubeconfig context")
	return cmd
}
