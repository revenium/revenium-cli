package anomalies

import (
	"fmt"
	"net/url"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/dryrun"
)

// dryRunMergeNote tells the operator that --dry-run previews only the overlay:
// the real run GETs the rule and PUTs the merged whole back (RESEARCH Pitfall 6).
const dryRunMergeNote = "note: --dry-run shows only the fields this update changes. A real run GETs the rule, merges these fields over it and PUTs the whole rule back; fields not shown, including filters and minSampleCount, are kept."

func newUpdateCmd() *cobra.Command {
	var (
		name  string
		scope cmd.AnomalyScope
	)

	c := &cobra.Command{
		Use:         "update <id>",
		Short:       "Update an anomaly detection rule",
		Annotations: map[string]string{"mutating": "true"},
		Long: `Update an anomaly detection rule.

The command GETs the rule, merges the fields you pass over it and PUTs the whole
rule back, so fields you do not pass keep their stored values.

Any --filter replaces the rule's whole filter list. --clear-filters empties it.
Omitting both keeps the stored filters unchanged. --min-sample-count replaces
the stored sample floor; omitting it keeps the stored value.

If an update leaves a QUALITY_RATE rule with no TASK_TYPE filter, a warning
on stderr says it now covers every job type.`,
		Args: cobra.MatchAll(cobra.ExactArgs(1), cmd.ValidResourceID),
		Example: `  # Update an anomaly rule name
  revenium anomalies update anom-123 --name "New Name"

  # Scope the rule to one job type (replaces the whole filter list)
  revenium anomalies update anom-123 --filter TASK_TYPE:IS:claim-review

  # Remove every filter from the rule
  revenium anomalies update anom-123 --clear-filters

  # Require 30 scored samples before the rule can fire
  revenium anomalies update anom-123 --min-sample-count 30`,
		RunE: func(c *cobra.Command, args []string) error {
			filters, err := cmd.ResolveAnomalyScope(c, scope)
			if err != nil {
				return err
			}

			id := args[0]
			path := "/v2/api/sources/ai/anomaly/" + url.PathEscape(id)
			updates := make(map[string]interface{})

			if c.Flags().Changed("name") {
				updates["name"] = name
			}
			cmd.ApplyAnomalyScope(c, updates, scope, filters)

			if len(updates) == 0 {
				return fmt.Errorf("no fields specified to update")
			}
			// The overlay, not which scope flags were named, is the gate:
			// --clear-filters=false is named but carries no filters.
			fs, scopeChanged := updates["filters"].([]interface{})

			if cmd.DryRun() {
				fmt.Fprintln(c.ErrOrStderr(), dryRunMergeNote)
				if scopeChanged {
					cmd.NoteUnscopedQualityRateDryRun(c.ErrOrStderr(), fs)
				}
				return dryrun.Render(cmd.Output, "update", "anomaly", path, updates)
			}

			// DoUpdate GETs the rule, flattens team.id to teamId and overlays
			// updates. No configured team is injected here: doing so could
			// re-home the rule into another team (RESEARCH Pitfall 2).
			var result map[string]interface{}
			if err := cmd.APIClient.DoUpdate(c.Context(), path, updates, &result); err != nil {
				return err
			}
			// Only a scope change can unscope the rule, so neither a rename nor
			// a --clear-filters=false that leaves the filters alone is warned.
			// The PUT response is the whole rule: the check costs no request.
			if scopeChanged {
				cmd.WarnUnscopedQualityRateAfterUpdate(c.ErrOrStderr(), result)
			}
			return renderAnomaly(result)
		},
	}

	c.Flags().StringVar(&name, "name", "", "Anomaly rule name")
	cmd.AddAnomalyScopeFlags(c, &scope)
	cmd.AddAnomalyClearFiltersFlag(c, &scope)

	return c
}
