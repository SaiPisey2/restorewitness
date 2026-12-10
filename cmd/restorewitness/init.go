package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"

	"github.com/SaiPisey2/restorewitness/internal/kube"
	"github.com/SaiPisey2/restorewitness/internal/scaffold"
)

// initClient builds the cluster client; tests replace it with a fake.
var initClient = func(kubeconfig, kctx string) (kubernetes.Interface, error) {
	c, err := kube.New(kubeconfig, kctx)
	if err != nil {
		return nil, err
	}
	return c.Kube, nil
}

// initWrite writes the drill file; tests replace it to simulate a failed write.
var initWrite = func(f *os.File, b []byte) error {
	_, err := f.Write(b)
	return err
}

func newInitCmd() *cobra.Command {
	var ns, backup, schedule, outFile, kubeconfig, kctx string
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Scaffold a drill file from a live namespace",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if ns == "" {
				return &exitError{code: 3, msg: "--namespace is required"}
			}
			if (backup == "") == (schedule == "") {
				return &exitError{code: 3, msg: "exactly one of --backup or --schedule is required"}
			}
			if outFile != "" {
				if _, err := os.Stat(outFile); err == nil {
					return &exitError{code: 3, msg: fmt.Sprintf("%s already exists; refusing to overwrite", outFile)}
				}
			}
			k, err := initClient(kubeconfig, kctx)
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			warn := func(s string) { fmt.Fprintln(cmd.ErrOrStderr(), "warning:", s) }
			data, err := scaffold.Build(cmd.Context(), k, scaffold.Options{Namespace: ns, Backup: backup, Schedule: schedule, Warn: warn})
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			if outFile == "" {
				_, err = cmd.OutOrStdout().Write(data)
				return err
			}
			f, err := os.OpenFile(outFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				return &exitError{code: 3, msg: fmt.Sprintf("write %s: %v", outFile, err)}
			}
			err = initWrite(f, data)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				_ = os.Remove(outFile) // a partial drill file must not be mistaken for a complete one
				return &exitError{code: 2, msg: fmt.Sprintf("write %s: %v", outFile, err)}
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&ns, "namespace", "", "namespace to scaffold the drill from")
	f.StringVar(&backup, "backup", "", "fixed Velero backup name")
	f.StringVar(&schedule, "schedule", "", "Velero schedule; the drill uses its latest Completed backup")
	f.StringVarP(&outFile, "output", "o", "", "write the drill file here instead of stdout (must not exist)")
	f.StringVar(&kubeconfig, "kubeconfig", "", "path to kubeconfig")
	f.StringVar(&kctx, "context", "", "kubeconfig context")
	return cmd
}
