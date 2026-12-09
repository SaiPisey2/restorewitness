package main

import (
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/SaiPisey2/restorewitness/internal/mcpserver"
)

func newMCPCmd() *cobra.Command {
	var runs string
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve run history over MCP (stdio, read-only)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if runs == "" {
				return &exitError{code: 3, msg: "--runs is required"}
			}
			return mcpserver.New(runs, version).Run(cmd.Context(), &mcp.StdioTransport{})
		},
	}
	cmd.Flags().StringVar(&runs, "runs", "", "directory holding run evidence bundles")
	return cmd
}
