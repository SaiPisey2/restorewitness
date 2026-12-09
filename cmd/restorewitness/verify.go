package main

import (
	"crypto/ed25519"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/SaiPisey2/restorewitness/internal/evidence"
)

func newVerifyCmd() *cobra.Command {
	var expect, pubPath string
	cmd := &cobra.Command{
		Use:   "verify DIR",
		Short: "Verify a signed evidence bundle",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("expect") && expect == "" {
				return &exitError{code: 3, msg: "--expect must not be empty"}
			}
			var pub ed25519.PublicKey
			if cmd.Flags().Changed("pub") {
				if pubPath == "" {
					return &exitError{code: 3, msg: "--pub must not be empty"}
				}
				p, err := evidence.LoadPublicKey(pubPath)
				if err != nil {
					return &exitError{code: 3, msg: err.Error()}
				}
				pub = p
				if expect != "" && evidence.Fingerprint(p) != expect {
					return &exitError{code: 3, msg: "--expect and --pub disagree"}
				}
			}
			res, err := evidence.Verify(args[0], expect, pub)
			if err != nil {
				return &exitError{code: 3, msg: err.Error()}
			}
			if !res.OK {
				for _, p := range res.Problems {
					fmt.Fprintln(cmd.OutOrStdout(), p)
				}
				return &exitError{code: 1, msg: "verification failed"}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "OK %s\n", res.Fingerprint)
			if !res.KeyPinned {
				fmt.Fprintln(cmd.ErrOrStderr(), "key is self-asserted; pin it with --expect")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&expect, "expect", "", "expected key fingerprint (SHA256:...)")
	cmd.Flags().StringVar(&pubPath, "pub", "", "public key file to pin")
	return cmd
}
