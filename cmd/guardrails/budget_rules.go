package guardrails

import (
	"fmt"
	"math"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/output"
)

// budgetRulesCmd is the parent budget-rules subcommand under guardrails.
var budgetRulesCmd = &cobra.Command{
	Use:   "budget-rules",
	Short: "Manage cost-control budget rules",
	Example: `  # List all budget rules
  revenium guardrails budget-rules list

  # Get a budget rule
  revenium guardrails budget-rules get <id>

  # Create a budget rule
  revenium guardrails budget-rules create --name "Q3 OpenAI Budget" --metric-type TOTAL_COST --window-type MONTHLY --action BLOCK --warn-threshold 800 --hard-limit 1000 --description "Caps monthly OpenAI spend"

  # Update a budget rule
  revenium guardrails budget-rules update <id> --name "New Name"

  # Delete a budget rule
  revenium guardrails budget-rules delete <id>`,
}

// initBudgetRules registers verbs onto budgetRulesCmd. Called from guardrails.go init().
func initBudgetRules() {
	budgetRulesCmd.AddCommand(newBudgetRulesListCmd())
	budgetRulesCmd.AddCommand(newBudgetRulesGetCmd())
	budgetRulesCmd.AddCommand(newBudgetRulesCreateCmd())
	budgetRulesCmd.AddCommand(newBudgetRulesUpdateCmd())
	budgetRulesCmd.AddCommand(newBudgetRulesDeleteCmd())
}

// tableDef defines the table layout (D-02): ID / Name / Status / Created.
// Column 2 is sourced from `enabled` (bool → "active"/"inactive") per RESEARCH D-03.
var tableDef = output.TableDef{
	Headers:      []string{"ID", "Name", "Status", "Created"},
	StatusColumn: 2,
}

// budgetRuleFiltersDef and budgetRuleChannelsDef are judged, never drawn. Each
// block renderRule prints below the table is selected by the response key it
// shows, so the same name selects it in a table as under --json, and the key
// appears in the list of available names when nothing matches.
var (
	budgetRuleFiltersDef = output.TableDef{
		Headers:      []string{"filters"},
		StatusColumn: -1,
	}
	budgetRuleChannelsDef = output.TableDef{
		Headers:      []string{"notificationChannelIds"},
		StatusColumn: -1,
	}
)

// str safely extracts a string value from a map, returning "" for missing or nil keys.
//
// INTEGRAL JSON NUMBERS ARE FORMATTED AS INTEGERS (code review WR-02).
// encoding/json decodes EVERY number into a float64, and fmt.Sprint formats a
// float with the %v verb — strconv's 'g' — which switches to scientific
// notation above a million. A seven-digit targetCount therefore reached the
// operator as "1e+06": abbreviated at exactly the magnitude where the figure
// carries the most weight, in a sentence whose whole job is to be read before
// a spend cap is written.
//
// The ten-to-the-fifteenth bound is where a float64 stops representing every
// integer exactly. Past it, printing an integer would itself be a claim the
// value no longer supports, so those keep going through fmt.Sprint. Infinities
// and NaN fall through for the same reason: NaN fails the truncation equality
// (it compares unequal to everything, itself included) and an infinity fails
// the bound.
//
// Everything else — strings, bools, objects, fractional numbers — is unchanged.
// The four other renderers in this package share this helper; their shipped
// fixtures (hardLimit 1000, warnThreshold 800) already rendered as digits under
// %v and render identically here.
func str(m map[string]interface{}, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if f, ok := v.(float64); ok && f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatInt(int64(f), 10)
	}
	return fmt.Sprint(v)
}

// boolStatus renders a bool field as "active"/"inactive" (RESEARCH D-03).
// Returns "" for missing/nil values; falls back to fmt.Sprint for non-bool types.
func boolStatus(m map[string]interface{}, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if b, ok := v.(bool); ok {
		if b {
			return "active"
		}
		return "inactive"
	}
	return fmt.Sprint(v)
}

// toRows converts a slice of budget-rule maps to table row strings.
func toRows(rules []map[string]interface{}) [][]string {
	rows := make([][]string, len(rules))
	for i, r := range rules {
		rows[i] = []string{
			str(r, "id"),
			str(r, "name"),
			boolStatus(r, "enabled"),
			output.TimestampVal(r, "created"),
		}
	}
	return rows
}

// renderRule renders a single budget rule as a single-row table (with optional
// trailing filters / notification-channels blocks) OR as JSON.
//
// In JSON mode (`--json`), cmd.Output.Render emits the full rule map verbatim;
// filters and notificationChannelIds round-trip "for free" through the map
// passthrough and we MUST NOT print the secondary blocks (they would
// contaminate the JSON output stream).
//
// In table mode, the ID/Name/Status/Created table is rendered first, then a
// "Filters:" block and a "Notification channels:" block. The blocks follow the
// --fields selection by their response keys (filters, notificationChannelIds):
// the table and each block are judged together, so a list naming only a block
// prints that block alone, a list naming only table columns prints no block,
// and a list naming none of them prints nothing. With no --fields everything
// prints as before, and an empty block prints nothing. When a --fields list
// narrows the output to a block whose key is present but empty or null, the
// block prints its heading and "(none)", so a selected block is never silent.
// After a create or update whose list matched nothing, the full output is
// printed exactly as with no list. An absent key is still not offered as a
// name, matching --json.
func renderRule(rule map[string]interface{}) error {
	rows := toRows([]map[string]interface{}{rule})
	if cmd.Output.IsJSON() {
		return cmd.Output.Render(tableDef, rows, rule)
	}

	sections := []output.Section{{Def: tableDef, Rows: rows}}
	filtersIdx, channelsIdx := -1, -1
	if _, ok := rule["filters"]; ok {
		filtersIdx = len(sections)
		sections = append(sections, output.Section{Def: budgetRuleFiltersDef})
	}
	if _, ok := rule["notificationChannelIds"]; ok {
		channelsIdx = len(sections)
		sections = append(sections, output.Section{Def: budgetRuleChannelsDef})
	}
	drawn := cmd.Output.SelectSections(sections...)

	if drawn[0] {
		if err := cmd.Output.RenderTable(tableDef, rows); err != nil {
			return err
		}
	}

	w := cmd.Output.Writer()

	// Filters block — a null or non-array value reads as empty. An empty block
	// is silent unless a --fields list narrowed the output to it, which prints
	// "(none)".
	if filtersIdx >= 0 && drawn[filtersIdx] {
		filtersRaw, _ := rule["filters"].([]interface{})
		if len(filtersRaw) == 0 && cmd.Output.Narrowing() {
			fmt.Fprintln(w, "Filters:")
			fmt.Fprintln(w, "  (none)")
		} else if len(filtersRaw) > 0 {
			fmt.Fprintln(w, "Filters:")
			for _, item := range filtersRaw {
				fmap, ok := item.(map[string]interface{})
				if !ok {
					// Defensive: skip malformed server responses rather than panic.
					continue
				}
				// Print as "  dimension operator value" so the three triple parts
				// are individually visible to substring-style assertions and easy
				// for humans to read.
				fmt.Fprintf(w, "  %s %s %s\n",
					str(fmap, "dimension"),
					str(fmap, "operator"),
					str(fmap, "value"),
				)
			}
		}
	}

	// Notification channels block — an empty block is silent unless a --fields
	// list narrowed the output to it, which prints "(none)".
	if channelsIdx >= 0 && drawn[channelsIdx] {
		chansRaw, _ := rule["notificationChannelIds"].([]interface{})
		if len(chansRaw) == 0 && cmd.Output.Narrowing() {
			fmt.Fprintln(w, "Notification channels:")
			fmt.Fprintln(w, "  (none)")
		} else if len(chansRaw) > 0 {
			fmt.Fprintln(w, "Notification channels:")
			for _, item := range chansRaw {
				fmt.Fprintf(w, "  %s\n", fmt.Sprint(item))
			}
		}
	}

	return nil
}
