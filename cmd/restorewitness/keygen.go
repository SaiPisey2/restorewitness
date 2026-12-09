package main

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"io/fs"

	"github.com/spf13/cobra"

	"github.com/SaiPisey2/restorewitness/internal/evidence"
)

func newKeygenCmd() *cobra.Command {
	var out string
	cmd := &cobra.Command{
		Use:   "keygen",
		Short: "Generate an ed25519 signing key pair",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			priv, err := evidence.GenerateKey()
			if err != nil {
				return &exitError{code: 2, msg: err.Error()}
			}
			if err := evidence.WriteKeyPair(out, priv); err != nil {
				code := 2
				if errors.Is(err, fs.ErrExist) {
					code = 3
				}
				return &exitError{code: code, msg: err.Error()}
			}
			fmt.Fprintln(cmd.OutOrStdout(), evidence.Fingerprint(priv.Public().(ed25519.PublicKey)))
			return nil
		},
	}
	cmd.Flags().StringVar(&out, "out", "rw", "key file prefix (writes PREFIX.key and PREFIX.pub)")
	return cmd
}
