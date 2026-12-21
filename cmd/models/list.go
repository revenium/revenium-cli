package models

import (
	"fmt"
	"net/url"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
)

func newListCmd() *cobra.Command {
	var search, provider string

	c := &cobra.Command{
		Use:   "list",
		Short: "List all AI models",
		Args:  cobra.NoArgs,
		Example: `  # List all AI models
  revenium models list

  # Search the catalogue by name
  revenium models list --search gpt-4o

  # Only one provider's models
  revenium models list --provider OPENAI

  # List models as JSON
  revenium models list --json`,
		RunE: func(c *cobra.Command, args []string) error {
			if c.Flags().Changed("search") {
				if err := refuseBlank("search", search); err != nil {
					return err
				}
			}
			if c.Flags().Changed("provider") {
				if err := refuseBlank("provider", provider); err != nil {
					return err
				}
			}

			q := url.Values{}
			if c.Flags().Changed("search") {
				q.Set("query", search)
			}
			if c.Flags().Changed("provider") {
				q.Set("provider", provider)
			}

			path := "/v2/api/sources/ai/models"
			if len(q) > 0 {
				path += "?" + q.Encode()
			}

			var models []map[string]interface{}
			if err := cmd.APIClient.DoList(c.Context(), path, cmd.ListOptsFromFlags(c), &models); err != nil {
				return err
			}
			if len(models) == 0 {
				if cmd.Output.IsJSON() {
					return cmd.Output.RenderJSON([]interface{}{})
				}
				fmt.Fprintln(c.OutOrStdout(), "No models found.")
				return nil
			}
			return cmd.Output.Render(modelTableDef, toModelRows(models), models)
		},
	}

	c.Flags().StringVar(&search, "search", "", "Only models whose name contains this text (a server-side search, not an exact match)")
	c.Flags().StringVar(&provider, "provider", "", "Only models from this provider (the server ignores case)")
	cmd.AddListFlags(c)
	return c
}
