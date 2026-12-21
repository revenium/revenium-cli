// Package logs implements the System log commands for the Revenium CLI.
package logs

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
)

// undocumentedNotice opens the help of every System log command. No published
// Revenium API spec describes the endpoint these commands read.
const undocumentedNotice = "Undocumented endpoint: no published Revenium API spec describes the System log, so it may change without notice."

// Cmd is the parent logs command, exported for registration in main.go. It
// has no persistent pre-run hook of its own, so the root's config and client
// hook runs for every subcommand.
var Cmd = &cobra.Command{
	Use:   "logs",
	Short: "Read platform logs",
	Example: `  # System log entries from the last 24 hours
  revenium logs system list

  # One entry in full, including its details
  revenium logs system get <log-id>`,
}

func init() {
	Cmd.AddCommand(newSystemCmd())
}

// newSystemCmd returns the `logs system` group. It carries the undocumented
// annotation, as each of its subcommands does.
func newSystemCmd() *cobra.Command {
	c := &cobra.Command{
		Use:         "system",
		Short:       "Read the System log (undocumented endpoint)",
		Annotations: map[string]string{"undocumented": "true"},
		Long: undocumentedNotice + `

The System log records how the platform processed your data, for example an
AI completion metric that failed or was priced at $0, a line item with no
subscriber credential, or a job that was created. Each entry has an operation
such as AI_COMPLETION_METRIC_PROCESSING, a status and free-text details.`,
	}
	c.AddCommand(newSystemListCmd())
	c.AddCommand(newSystemGetCmd())
	return c
}

// str safely extracts a string value from a map, returning "" for missing or
// nil keys. A package-local copy of the helper cmd/sessions carries, for the
// reason it gives there: package logs cannot import one from another command
// package.
func str(m map[string]interface{}, key string) string {
	if v, ok := m[key]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

// plainText returns s without any control character (C0, tab and newline
// included, DEL and C1) and without any Unicode format character (category
// Cf: bidi overrides and isolates, zero-width characters, the byte-order mark,
// the soft hyphen). Entry fields come from the server and are printed into a
// terminal, so a value cannot carry an escape sequence into it, nor visually
// reorder or hide part of a cell. A zero-width joiner is Cf too, so an emoji
// joined sequence shows as its parts. The --json output keeps the server's
// text unchanged. A package-local copy of the cmd/metrics helper of the same
// name.
func plainText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}
