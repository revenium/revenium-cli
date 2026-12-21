// Package anomalies implements the anomaly detection rule CRUD commands for the Revenium CLI.
package anomalies

import (
	"fmt"
	"math"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/output"
)

// Cmd is the parent anomalies command, exported for registration in main.go.
var Cmd = &cobra.Command{
	Use:   "anomalies",
	Short: "Manage AI anomaly detection rules",
	Example: `  # List all anomaly detection rules
  revenium anomalies list

  # Get a specific anomaly rule
  revenium anomalies get anom-123

  # Create an anomaly detection rule
  revenium anomalies create --name "High Cost Alert"`,
}

func init() {
	Cmd.AddCommand(newListCmd())
	Cmd.AddCommand(newGetCmd())
	Cmd.AddCommand(newCreateCmd())
	Cmd.AddCommand(newUpdateCmd())
	Cmd.AddCommand(newDeleteCmd())
	Cmd.AddCommand(newClearCmd())
	Cmd.AddCommand(newDimensionsCmd())
}

// tableDef defines the table layout for anomaly output. Status keeps index 2
// and Created stays last, so --fields selections of the earlier headers keep
// working (D-33-14).
var tableDef = output.TableDef{
	Headers:      []string{"ID", "Name", "Status", "Filters", "Min Samples", "Created"},
	StatusColumn: 2,
}

// undeclared is what a cell renders as when the server sent no value (absent,
// null or empty), matching the cmd/jobs convention.
const undeclared = "—"

// toRows converts a slice of anomaly maps to table row strings.
func toRows(anomalies []map[string]interface{}) [][]string {
	rows := make([][]string, len(anomalies))
	for i, a := range anomalies {
		name := str(a, "name")
		if name == "" {
			name = str(a, "label")
		}
		rows[i] = []string{
			str(a, "id"),
			name,
			enabledCell(a),
			formatFilters(a["filters"]),
			minSamplesCell(a),
			output.TimestampVal(a, "created"),
		}
	}
	return rows
}

// enabledCell renders the boolean enabled field as enabled/disabled. The spec
// has no status property, so anything other than a boolean is undeclared.
func enabledCell(a map[string]interface{}) string {
	if b, ok := a["enabled"].(bool); ok {
		if b {
			return "enabled"
		}
		return "disabled"
	}
	return undeclared
}

// formatFilters renders a rule's filters through cmd.FormatAnomalyFilters,
// which the guardrail extra-scope note shares, so the two cannot drift. See
// that function for the format and its ambiguity caveat. A rule that declares
// no filter renders as undeclared.
func formatFilters(v interface{}) string {
	if s := cmd.FormatAnomalyFilters(v); s != "" {
		return s
	}
	return undeclared
}

// minSamplesCell renders minSampleCount. It never goes through str() or
// fmt.Sprint, which emit exponent form for a JSON number at or above 1e6.
func minSamplesCell(a map[string]interface{}) string {
	v, ok := a["minSampleCount"]
	if !ok || v == nil {
		return undeclared
	}
	f, ok := v.(float64)
	if !ok {
		return undeclared
	}
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// str safely extracts a string value from a map, returning "" for missing or nil keys.
func str(m map[string]interface{}, key string) string {
	if v, ok := m[key]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

// renderAnomaly renders a single anomaly as a single-row table or JSON.
func renderAnomaly(anomaly map[string]interface{}) error {
	return cmd.Output.Render(tableDef, toRows([]map[string]interface{}{anomaly}), anomaly)
}
