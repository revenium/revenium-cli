// Package models implements the AI model CRUD commands for the Revenium CLI.
package models

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// Cmd is the parent models command, exported for registration in main.go.
var Cmd = &cobra.Command{
	Use:   "models",
	Short: "Manage AI models and pricing",
	Example: `  # List all AI models
  revenium models list

  # Get a specific model
  revenium models get abc-123`,
}

func init() {
	Cmd.AddCommand(newListCmd())
	Cmd.AddCommand(newGetCmd())
	Cmd.AddCommand(newLookupCmd())
	Cmd.AddCommand(newUpdateCmd())
	Cmd.AddCommand(newDeleteCmd())
	Cmd.AddCommand(newCreateCmd())
	Cmd.AddCommand(newCloneCmd())
	Cmd.AddCommand(newHistoryCmd())
	Cmd.AddCommand(newRatesCmd())
	Cmd.AddCommand(pricingCmd)
	initPricing()
}

// modelTableDef defines the table layout for model output.
var modelTableDef = output.TableDef{
	Headers:      []string{"ID", "Name", "Provider", "Mode", "Created"},
	StatusColumn: -1,
}

// toModelRows converts a slice of model maps to table row strings.
func toModelRows(models []map[string]interface{}) [][]string {
	rows := make([][]string, len(models))
	for i, m := range models {
		rows[i] = []string{
			str(m, "id"),
			str(m, "name"),
			str(m, "provider"),
			str(m, "mode"),
			output.TimestampVal(m, "created"),
		}
	}
	return rows
}

// str safely extracts a string value from a map, returning "" for missing or nil keys.
func str(m map[string]interface{}, key string) string {
	if v, ok := m[key]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

// refuseBlank refuses a filter flag that was given but holds only whitespace.
// Sending it would hand the server an empty filter, whose meaning is not
// defined, and on the catalogue would fetch every row; so it is refused before
// any request.
func refuseBlank(flag, value string) error {
	if strings.TrimSpace(value) != "" {
		return nil
	}
	return &apierrors.ValidationError{Message: "--" + flag + " must not be empty"}
}

// maxCandidates bounds how many matching models a lookup refusal lists. Past
// it the refusal says how many more matched, so a cut list never reads as
// complete.
const maxCandidates = 20

// modelScope says whether a catalogue row is a global model or a team's copy.
// A global row carries `team: null` (or no `team` key); a team row carries the
// team's metadata object, named by its label, or by its id when the label is
// empty. The value is sanitised because it is printed to a terminal.
func modelScope(m map[string]interface{}) string {
	team, ok := m["team"]
	if !ok || team == nil {
		return "global"
	}
	obj, ok := team.(map[string]interface{})
	if !ok {
		return "team " + apierrors.SanitizeHeaderValue(fmt.Sprint(team))
	}
	if label := apierrors.SanitizeHeaderValue(str(obj, "label")); label != "" {
		return "team " + label
	}
	if id := apierrors.SanitizeHeaderValue(str(obj, "id")); id != "" {
		return "team " + id
	}
	return "team"
}

// noModelMatch reports that no catalogue model has the name, as a 404 so the
// command exits 3.
func noModelMatch(name, provider string) error {
	msg := fmt.Sprintf("No model named %q is in the catalog.", name)
	if provider != "" {
		msg = fmt.Sprintf("No model named %q with provider %q is in the catalog.", name, provider)
	}
	return &apierrors.APIError{StatusCode: 404, Message: msg}
}

// modelAmbiguity refuses a lookup whose name matched several models: names
// that differ only in case, or team copies of a global model. Each candidate
// is listed in the order the server returned it, with its name, provider, id
// and scope, so the caller can choose; lookup never picks one. --provider is
// suggested only when the candidates' providers differ, because the server
// matches the provider ignoring case and so cannot split rows that share one.
// Every server-supplied cell is sanitised because the message is printed to a
// terminal. The error is a plain ValidationError (exit 4).
func modelAmbiguity(name, provider string, rows []map[string]interface{}) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%d models are named %q", len(rows), name)
	if provider != "" {
		fmt.Fprintf(&b, " with provider %q", provider)
	}
	b.WriteString(", so lookup will not pick one:\n")
	for i, r := range rows {
		if i == maxCandidates {
			// ASCII on purpose: the message may reach a terminal that
			// cannot render an ellipsis character.
			fmt.Fprintf(&b, "  and %d more\n", len(rows)-maxCandidates)
			break
		}
		fmt.Fprintf(&b, "  %s  %s  %s  %s\n",
			apierrors.SanitizeHeaderValue(str(r, "name")),
			apierrors.SanitizeHeaderValue(str(r, "provider")),
			apierrors.SanitizeHeaderValue(str(r, "id")),
			apierrors.SanitizeHeaderValue(modelScope(r)))
	}
	if providersDiffer(rows) {
		fmt.Fprintf(&b, "Narrow it with --provider and one of the providers above, "+
			"or list them all as data with: revenium models list --search %q --json", name)
	} else {
		fmt.Fprintf(&b, "They share one provider, so --provider cannot narrow them; "+
			"list them all as data with: revenium models list --search %q --json", name)
	}
	return &apierrors.ValidationError{Message: b.String()}
}

// providersDiffer reports whether the rows name more than one provider,
// ignoring case as the server's provider filter does.
func providersDiffer(rows []map[string]interface{}) bool {
	if len(rows) < 2 {
		return false
	}
	for _, r := range rows[1:] {
		if !strings.EqualFold(str(r, "provider"), str(rows[0], "provider")) {
			return true
		}
	}
	return false
}

// renderModel renders a single model as a single-row table or JSON.
func renderModel(model map[string]interface{}) error {
	return cmd.Output.Render(modelTableDef, toModelRows([]map[string]interface{}{model}), model)
}
