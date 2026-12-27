package cli

import (
	"encoding/json"
	"os"

	"github.com/dev-toolings/ghostchrome/internal/core/activation"
	"github.com/spf13/cobra"
)

func init() {
	for name, description := range map[string]string{
		"ps": "Inspect the on-demand MCP worker without waking it",
		"gc": "Collect idle on-demand MCP sessions without waking the worker",
	} {
		rootCmd.AddCommand(&cobra.Command{Use: name, Short: description, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			status, err := activation.Inspect(home, name == "gc")
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(status)
		}})
	}
}
