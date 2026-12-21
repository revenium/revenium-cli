package jobs

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
)

// newGuardrailGetCmd builds `revenium jobs types guardrail get <type>` —
// JOBS-21 SC2.
//
// The rule rendered is the list item the lookup returned, untouched. It is an
// EntityModelAIAnomalyResource_Read, which already carries filters,
// minSampleCount and firingState, so no second GET on the rule is made and
// --json is the server resource verbatim (D-33-03).
func newGuardrailGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <type>",
		Short: "Show a job type's quality guardrail",
		Args:  cobra.MatchAll(cobra.ExactArgs(1), cmd.ValidResourceID), // CF-17
		Example: `  # Show the quality guardrail for a job type
  revenium jobs types guardrail get claim-review

  # As JSON for scripting; prints null when the type has no guardrail
  revenium jobs types guardrail get claim-review --json`,
		RunE: func(c *cobra.Command, args []string) error {
			// D-33-15: refuse before anything reaches the wire. This must
			// stay the first statement.
			if err := requireTeam(); err != nil {
				return err
			}

			// Two or more matches refuse here, listing every id (D-33-04).
			rule, nearMisses, err := lookupGuardrail(c.Context(), args[0])
			if err != nil {
				return err
			}

			// The deliberate empty state (D-27-09). JSON gets `null`, not
			// `{}`: an empty object would read as a guardrail with no
			// fields. Near-misses are named on stderr, so "no guardrail"
			// beside another QUALITY_RATE rule on the type is visible.
			if rule == nil {
				if cmd.Output.IsJSON() {
					if err := cmd.Output.RenderJSON(nil); err != nil {
						return err
					}
				} else {
					fmt.Fprintln(c.OutOrStdout(), noGuardrailSentence)
				}
				noteGuardrailNearMisses(c.ErrOrStderr(), nearMisses, args[0])
				return nil
			}
			// In JSON mode too: stderr is never the JSON document.
			noteGuardrailExtraScope(c.ErrOrStderr(), rule, args[0])
			noteGuardrailNearMisses(c.ErrOrStderr(), nearMisses, args[0])
			return renderGuardrail(rule)
		},
	}
}

// guardrailExtraScope returns the filters on rule that scope it by something
// other than TASK_TYPE, in server order. Non-map elements, and a null or absent
// `filters`, yield nil.
func guardrailExtraScope(rule map[string]interface{}) []interface{} {
	filters, _ := rule["filters"].([]interface{})
	var extra []interface{}
	for _, f := range filters {
		m, ok := f.(map[string]interface{})
		if !ok {
			continue
		}
		if dim, _ := m["dimension"].(string); dim == "TASK_TYPE" {
			continue
		}
		extra = append(extra, m)
	}
	return extra
}

// noteGuardrailExtraScope tells the operator, on w, that jobType's guardrail
// also filters on another dimension (for example MODEL), so it alerts on fewer
// jobs than the whole type. It writes nothing when the TASK_TYPE filter is the
// rule's only scope, and makes no request.
//
// The scope is server text the console can edit, so it is %q-quoted: a newline
// or escape byte in a value cannot forge a line or reach the terminal raw.
// jobType is the operator's own argument, already checked by
// cmd.ValidResourceID, so it is printed as typed.
func noteGuardrailExtraScope(w io.Writer, rule map[string]interface{}, jobType string) {
	scope := cmd.FormatAnomalyFilters(guardrailExtraScope(rule))
	if scope == "" {
		return
	}
	fmt.Fprintf(w, "note: this guardrail is also scoped by %q, so it alerts only on %s jobs that also match that scope.\n",
		scope, jobType)
}
