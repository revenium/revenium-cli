package jobs

import (
	"fmt"
	"net/url"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/dryrun"
	"github.com/revenium/revenium-cli/internal/resource"
)

// newGuardrailDeleteCmd builds `revenium jobs types guardrail delete <type>` —
// JOBS-21, D-33-02.
//
// It deletes exactly the one rule lookupGuardrail returns, and nothing else:
// with no match it deletes nothing and exits 0, so scripted teardown can run
// twice; with two or more it refuses, because deleting one of several would
// be a guess (D-33-04). Near-misses (isNearGuardrailFor) are named on stderr
// and never deleted.
//
// Order inside RunE is load-bearing:
//
//  1. requireTeam() — the lookup is only meaningful inside one team (D-33-15).
//  2. --dry-run, before the lookup: zero requests, the lookup GET included
//     (D-33-16). The rule id is therefore unknown, hence `{id?}`.
//  3. The lookup, then nothing (no match), confirm and DELETE (one match), or
//     refuse (two or more).
func newGuardrailDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "delete <type>",
		Short:       "Delete a job type's quality guardrail",
		Annotations: map[string]string{"mutating": "true"},                   // D-16
		Args:        cobra.MatchAll(cobra.ExactArgs(1), cmd.ValidResourceID), // CF-17
		Example: `  # Delete the quality guardrail for a job type (asks first on a terminal)
  revenium jobs types guardrail delete claim-review

  # Delete without confirmation; succeeds when there is no guardrail
  revenium jobs types guardrail delete claim-review --yes

  # Preview without sending anything
  revenium jobs types guardrail delete claim-review --dry-run

  # Disable the guardrail instead of deleting it
  revenium jobs types guardrail set claim-review --enabled=false`,
		RunE: func(c *cobra.Command, args []string) error {
			jobType := args[0]

			// D-33-15: refuse before anything reaches the wire. This must
			// stay the first statement.
			if err := requireTeam(); err != nil {
				return err
			}

			if cmd.DryRun() {
				fmt.Fprintf(c.ErrOrStderr(),
					"note: --dry-run skipped the guardrail lookup, so no request was made. "+
						"A real run deletes the quality guardrail for %s if there is one, "+
						"and does nothing if there is none.\n", jobType)
				return dryrun.Render(cmd.Output, "delete", "quality guardrail", "/v2/api/sources/ai/anomaly/{id?}", nil)
			}

			rule, nearMisses, err := lookupGuardrail(c.Context(), jobType)
			if err != nil {
				return err
			}

			// Nothing to delete is success, not an error (D-33-02). A
			// near-miss is named, not deleted, so the no-op is visible.
			if rule == nil {
				if cmd.Output.IsJSON() {
					// Both documents carry deleted, id and jobType, so a
					// selection behaves the same on either path.
					if err := cmd.Output.RenderJSON(map[string]interface{}{"deleted": false, "id": nil, "jobType": jobType}); err != nil {
						return err
					}
				} else if !cmd.Output.IsQuiet() {
					fmt.Fprintln(c.OutOrStdout(), noGuardrailSentence)
				}
				noteGuardrailNearMisses(c.ErrOrStderr(), nearMisses, jobType)
				return nil
			}

			id, _ := rule["id"].(string)
			if id == "" {
				// Never fall back to the collection path.
				return fmt.Errorf("quality guardrail for job type %q has no id", jobType)
			}

			// Both notes print before the confirmation, so the operator
			// knows what the guardrail scopes (IN-03) and which other
			// QUALITY_RATE rules stay before answering.
			noteGuardrailExtraScope(c.ErrOrStderr(), rule, jobType)
			noteGuardrailNearMisses(c.ErrOrStderr(), nearMisses, jobType)

			ok, err := resource.ConfirmDelete("quality guardrail", id, cmd.YesMode(), cmd.Output.IsJSON())
			if err != nil {
				return err
			}
			if !ok {
				return nil
			}

			if err := cmd.APIClient.Do(c.Context(), "DELETE", "/v2/api/sources/ai/anomaly/"+url.PathEscape(id), nil, nil); err != nil {
				return err
			}

			if cmd.Output.IsJSON() {
				return cmd.Output.RenderJSON(map[string]interface{}{"deleted": true, "id": id, "jobType": jobType})
			}
			if !cmd.Output.IsQuiet() {
				fmt.Fprintf(c.OutOrStdout(), "Deleted quality guardrail %s for job type %s.\n", id, jobType)
			}
			return nil
		},
	}
}
