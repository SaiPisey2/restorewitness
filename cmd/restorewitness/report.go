package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/SaiPisey2/restorewitness/internal/audit"
)

func newReportCmd() *cobra.Command {
	var runs, expect, pubPath, format, out string
	since := 2160 * time.Hour
	cmd := &cobra.Command{
		Use:   "report",
		Short: "Summarise a directory of evidence bundles for an auditor",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if runs == "" {
				return &exitError{code: 3, msg: "--runs is required"}
			}
			if format != "html" && format != "md" && format != "json" {
				return &exitError{code: 3, msg: fmt.Sprintf("--format must be html, md or json, got %q", format)}
			}
			if since < 0 {
				return &exitError{code: 3, msg: "--since must not be negative"}
			}
			if cmd.Flags().Changed("out") && out == "" {
				return &exitError{code: 3, msg: "-o must not be empty"}
			}
			pub, err := resolvePin(cmd, expect, pubPath)
			if err != nil {
				return err
			}
			sum, err := audit.Collect(runs, since, expect, pub, time.Now().UTC())
			if err != nil {
				return &exitError{code: 3, msg: err.Error()}
			}
			var data []byte
			switch format {
			case "html":
				data, err = audit.RenderHTML(sum)
			case "json":
				data, err = audit.RenderJSON(sum)
			default:
				data = audit.RenderMarkdown(sum)
			}
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			if out == "" || out == "-" {
				if _, err := cmd.OutOrStdout().Write(data); err != nil {
					return &exitError{code: 2, msg: err.Error()}
				}
			} else if err := writeFileAtomic(out, data); err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			if sum.Pinned && sum.InvalidTotal > 0 {
				return &exitError{code: 1, msg: fmt.Sprintf("%d invalid evidence bundle(s)", sum.InvalidTotal)}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&runs, "runs", "", "directory holding run evidence bundles")
	cmd.Flags().DurationVar(&since, "since", since, "only include runs started within this duration (0 for all)")
	cmd.Flags().StringVar(&expect, "expect", "", "expected key fingerprint (SHA256:...)")
	cmd.Flags().StringVar(&pubPath, "pub", "", "public key file to pin")
	cmd.Flags().StringVar(&format, "format", "html", "output format: html, md or json")
	cmd.Flags().StringVarP(&out, "out", "o", "", "write the report to this file (default stdout)")
	return cmd
}

// writeFileAtomic replaces path via a temp file in the same directory.
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".report-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
