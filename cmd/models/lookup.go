package models

import (
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
)

// newLookupCmd returns the `lookup --name <name>` sub-command. It reads the
// model catalogue list with `query` and `exactMatch=true` rather than a
// by-name path, because a model name containing `/` (openai/gpt-4o-mini)
// cannot travel in a path segment. Every page is fetched, so the number of
// matches is complete: none is a miss (exit 3), one is rendered, and several
// are refused with the candidates listed (exit 4).
func newLookupCmd() *cobra.Command {
	var name, provider string
	c := &cobra.Command{
		Use:   "lookup",
		Short: "Look up an AI model by its exact name",
		Long: `Look up an AI model by its exact name.

Prints the one catalogue model whose name matches --name, ignoring case.
If no model matches, lookup exits 3. If several match (names that differ
only in case, or team copies of a global model), lookup exits 4 and lists
them; it never picks one. --provider narrows the match to one provider.
To see every candidate as data, run:
  revenium models list --search <name> --json`,
		Args: cobra.NoArgs,
		Example: `  # Look up a model by name (names containing / work)
  revenium models lookup --name openai/gpt-4o-mini

  # As JSON
  revenium models lookup --name openai/gpt-4o-mini --json

  # Narrow a name several providers share
  revenium models lookup --name gpt-4o-mini --provider OPENAI`,
		RunE: func(c *cobra.Command, args []string) error {
			if err := refuseBlank("name", name); err != nil {
				return err
			}
			if c.Flags().Changed("provider") {
				if err := refuseBlank("provider", provider); err != nil {
					return err
				}
			}

			q := url.Values{}
			q.Set("query", name)
			q.Set("exactMatch", "true")
			if c.Flags().Changed("provider") {
				q.Set("provider", provider)
			}
			path := "/v2/api/sources/ai/models?" + q.Encode()

			var models []map[string]interface{}
			if err := cmd.APIClient.DoList(c.Context(), path, api.ListOptions{Page: -1, PageSize: -1, FetchAll: true}, &models); err != nil {
				return err
			}
			models = sameModelName(models, name)
			switch len(models) {
			case 0:
				return noModelMatch(name, provider)
			case 1:
				return renderModel(models[0])
			default:
				return modelAmbiguity(name, provider, models)
			}
		},
	}
	c.Flags().StringVar(&name, "name", "", "Exact name of the AI model to look up (case is ignored)")
	c.Flags().StringVar(&provider, "provider", "", "Narrow the lookup to one provider (the server ignores case)")
	_ = c.MarkFlagRequired("name")
	return c
}

// sameModelName keeps, in order, the rows whose name equals name ignoring
// case. The server's exactMatch already does this; the check means a host
// that ignores the switch and answers substring hits cannot turn them into a
// match or a spurious refusal. Every case variant passes, so no case is
// preferred.
func sameModelName(rows []map[string]interface{}, name string) []map[string]interface{} {
	kept := make([]map[string]interface{}, 0, len(rows))
	for _, r := range rows {
		if strings.EqualFold(str(r, "name"), name) {
			kept = append(kept, r)
		}
	}
	return kept
}
