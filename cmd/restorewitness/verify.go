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
			pub, err := resolvePin(cmd, expect, pubPath)
			if err != nil {
				return err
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

// resolvePin validates --expect and --pub and returns the loaded public key, if any.
func resolvePin(cmd *cobra.Command, expect, pubPath string) (ed25519.PublicKey, error) {
	if cmd.Flags().Changed("expect") && expect == "" {
		return nil, &exitError{code: 3, msg: "--expect must not be empty"}
	}
	if !cmd.Flags().Changed("pub") {
		return nil, nil
	}
	if pubPath == "" {
		return nil, &exitError{code: 3, msg: "--pub must not be empty"}
	}
	p, err := evidence.LoadPublicKey(pubPath)
	if err != nil {
		return nil, &exitError{code: 3, msg: err.Error()}
	}
	if expect != "" && evidence.Fingerprint(p) != expect {
		return nil, &exitError{code: 3, msg: "--expect and --pub disagree"}
	}
	return p, nil
}
