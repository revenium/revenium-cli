// Package cmd implements the Cobra command tree for the Revenium CLI.
package cmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/revenium/revenium-cli/cmd/config"
	"github.com/revenium/revenium-cli/internal/api"
	internalconfig "github.com/revenium/revenium-cli/internal/config"
	"github.com/revenium/revenium-cli/internal/output"
)

// APIClient is the shared API client, initialized in PersistentPreRunE
// and accessible to all subcommands.
var APIClient *api.Client

// Output is the shared output formatter, initialized in PersistentPreRunE
// and accessible to all subcommands.
var Output *output.Formatter

// verbose controls verbose output mode.
var verbose bool

// jsonMode controls JSON output mode (legacy --json flag).
var jsonMode bool

// outputFormat controls the output format (--output flag).
var outputFormat string

// fieldsFlag controls field filtering (--fields flag).
var fieldsFlag string

// quiet controls quiet output mode (suppress non-error output).
var quiet bool

// noPager disables the pager for terminal output.
var noPager bool

// yesMode controls whether to skip confirmation prompts.
var yesMode bool

// dryRun controls dry-run mode for mutation commands.
var dryRun bool

// Global config-override flags. Each backs a persistent --<name> flag that is
// bound to Viper in init(), letting it override env/config for a single
// invocation via Viper's precedence chain (flag > env > file > default).
var (
	apiKeyFlag   string
	apiURLFlag   string
	teamIDFlag   string
	tenantIDFlag string
	ownerIDFlag  string
)

// rootCmd is the base command for the Revenium CLI.
var rootCmd = &cobra.Command{
	Use:   "revenium",
	Short: "Manage your Revenium account",
	Long: `Manage your Revenium account from the command line. Configure API access,
manage resources, and monitor usage.

Configuration:
  Config file:  ~/.config/revenium/config.yaml
  Valid keys:   key, api-url, team-id, tenant-id, owner-id, analytics-api-url

  key                 Your Revenium API key (required)
  api-url             API base URL (default https://api.revenium.ai/profitstream)
  team-id             Team ID for multi-tenant access
  tenant-id           Tenant ID
  owner-id            Owner ID
  analytics-api-url   Analytics API base URL (default https://app.revenium.ai)

Global Override Flags:
  --api-key     Override the configured API key for this invocation
  --api-url     Override the configured API base URL for this invocation
  --team-id     Override the configured team ID for this invocation
  --tenant-id   Override the configured tenant ID for this invocation
  --owner-id    Override the configured owner ID for this invocation

  Each flag overrides the corresponding config value for a single invocation
  and is available on every subcommand.

Environment Variables:
  REVENIUM_API_KEY              Overrides "key"
  REVENIUM_API_URL              Overrides "api-url"
  REVENIUM_TEAM_ID              Overrides "team-id"
  REVENIUM_TENANT_ID            Overrides "tenant-id"
  REVENIUM_OWNER_ID             Overrides "owner-id"
  REVENIUM_ANALYTICS_API_URL    Overrides "analytics-api-url"
  REVENIUM_OUTPUT_FORMAT        Default output format ("json" or "table")
  REVENIUM_PAGER                Pager for terminal output (default "less -FRX");
                                an empty value or "cat" disables paging
  PAGER                         Pager used when REVENIUM_PAGER is unset

  Precedence (highest to lowest): flag > env var > config file > default.

Output Formats:
  table (default)   Human-readable tables with styled borders
  json              Machine-readable JSON, suitable for scripting and piping to jq

  Resolution order: --json flag > --output flag > REVENIUM_OUTPUT_FORMAT env > table
  Use --fields to limit output to the named columns or response keys. Under
  --json a name selects a top-level key; in a table it selects a column by its
  header, and in a key/value table the row for a top-level key. A header that
  is not a key (such as Engineer) selects only in a table, and a key the table
  does not show, or shows under other names, selects only under --json. A
  name that matches nothing is reported on stderr. If no name matches
  anything, a read command prints nothing and exits 4; a command that has
  already made its change prints its full output, reports the names on stderr
  and exits 0. Output that is only a sentence, or an empty list, is not
  judged. A sentence that stands in for an empty section of a longer output,
  and the no-sub-teams sentence of guardrails org-unit-group-preview, are
  judged against the columns of the table they replace. --dry-run previews
  are printed whole.
  Use --quiet to suppress non-error output (useful in scripts).

  On a terminal, output is shown through a pager: REVENIUM_PAGER, then PAGER,
  then "less -FRX". Use --no-pager to print directly. Piped or redirected
  output is never paged, and neither are prompts or errors.

Exit Codes:
  0   Success
  1   General / unknown error
  2   Authentication error (invalid or missing API key)
  3   Resource not found, or a lookup (models lookup, metrics completions get) that matched nothing
  4   Validation error (bad request, a --fields list that matched nothing in a read command's output, or a lookup that matched several records; they are listed on stderr)
  5   Network / connection failure

  In JSON mode, errors are written to stderr as structured JSON including the exit code; warnings and notes stay plain text.

Programmatic Discovery:
  Use "revenium schema" to dump the full CLI command tree as machine-readable JSON.
  This includes all commands, flags, types, defaults, and required markers.`,
	Example: `  # Configure your API key
  revenium config set key your-api-key

  # View current configuration
  revenium config show

  # List sources (after configuration)
  revenium sources list

  # JSON output for scripting
  revenium sources list --output json

  # Filter fields
  revenium sources list --fields id,name,status

  # Preview a mutation without executing
  revenium sources create --name "My API" --type API --dry-run`,
	SilenceErrors: true,
	SilenceUsage:  true,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		// Resolve effective JSON mode:
		// --json flag > --output flag > REVENIUM_OUTPUT_FORMAT env > default table
		effectiveJSON := jsonMode
		if !effectiveJSON {
			if outputFormat != "" {
				effectiveJSON = strings.EqualFold(outputFormat, "json")
			} else if envFormat := os.Getenv("REVENIUM_OUTPUT_FORMAT"); envFormat != "" {
				effectiveJSON = strings.EqualFold(envFormat, "json")
			}
		}

		// Always initialize the output formatter so all commands can use it
		Output = output.New(effectiveJSON, quiet)
		if !noPager {
			enablePager(cmd.Root())
		}

		// Apply field filtering if --fields is set
		if fieldsFlag != "" {
			fields := strings.Split(fieldsFlag, ",")
			Output.SetFields(fields)
		}

		// Skip config loading for version, config, schema, and completion commands
		if cmd.Name() == "version" || cmd.Name() == "schema" || cmd.Parent() != nil && cmd.Parent().Name() == "config" || cmd.Name() == "config" {
			return nil
		}
		// Completion commands (bash, zsh, fish, powershell) are children of
		// the Cobra-generated "completion" command and don't need API access.
		// Only match when "completion" is a direct child of the root command
		// to avoid collisions with subcommands like "meter completion".
		for p := cmd; p != nil; p = p.Parent() {
			if p.Name() == "completion" && p.Parent() != nil && p.Parent().Parent() == nil {
				return nil
			}
		}

		cfg, err := internalconfig.Load()
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}

		if cfg.APIKey == "" {
			return fmt.Errorf("No API key configured. Run `revenium config set key <your-key>` to fix.")
		}

		APIClient = api.NewClient(cfg.APIURL, cfg.APIKey, cfg.TeamID, cfg.TenantID, cfg.OwnerID, verbose)
		APIClient.AnalyticsBaseURL = cfg.AnalyticsAPIURL
		APIClient.Quiet = quiet
		// A change sent by this invocation means --fields can no longer fail it.
		APIClient.OnChange = Output.MarkChanged
		return nil
	},
}

// JSONMode returns true if JSON output mode is active (via --json, --output json,
// or REVENIUM_OUTPUT_FORMAT=json). Used by main.go to decide error rendering format.
func JSONMode() bool {
	if jsonMode {
		return true
	}
	if strings.EqualFold(outputFormat, "json") {
		return true
	}
	if envFormat := os.Getenv("REVENIUM_OUTPUT_FORMAT"); strings.EqualFold(envFormat, "json") {
		return true
	}
	return false
}

// YesMode returns true if --yes flag is active. Used by subcommands
// to skip confirmation prompts.
func YesMode() bool {
	return yesMode
}

// DryRun returns true if --dry-run flag is active.
func DryRun() bool {
	return dryRun
}

func init() {
	rootCmd.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "Enable verbose output")
	rootCmd.PersistentFlags().BoolVar(&jsonMode, "json", false, "Output as JSON")
	rootCmd.PersistentFlags().StringVar(&outputFormat, "output", "", "Output format: json, table (default table)")
	rootCmd.PersistentFlags().StringVar(&fieldsFlag, "fields", "", "Comma-separated column headers or response keys to include, matched ignoring case, spaces and punctuation; top-level keys only (nested paths such as organization.label are not supported)")
	rootCmd.PersistentFlags().BoolVarP(&quiet, "quiet", "q", false, "Suppress non-error output")
	rootCmd.PersistentFlags().BoolVar(&noPager, "no-pager", false, "Print output directly instead of through a pager")
	rootCmd.PersistentFlags().BoolVarP(&yesMode, "yes", "y", false, "Skip confirmation prompts")
	rootCmd.PersistentFlags().BoolVar(&dryRun, "dry-run", false, "Preview the action without executing it")

	// Global config-override flags: each overrides the configured value for a
	// single invocation. Default "" so an unset flag falls through to env/file
	// via Viper's precedence chain.
	rootCmd.PersistentFlags().StringVar(&apiKeyFlag, "api-key", "", "Override the configured API key for this invocation")
	rootCmd.PersistentFlags().StringVar(&apiURLFlag, "api-url", "", "Override the configured API base URL for this invocation")
	rootCmd.PersistentFlags().StringVar(&teamIDFlag, "team-id", "", "Override the configured team ID for this invocation")
	rootCmd.PersistentFlags().StringVar(&tenantIDFlag, "tenant-id", "", "Override the configured tenant ID for this invocation")
	rootCmd.PersistentFlags().StringVar(&ownerIDFlag, "owner-id", "", "Override the configured owner ID for this invocation")

	// Bind the override flags to the global Viper instance so the existing
	// config.Load() resolution picks them up transparently. Binding lives in
	// init() (not PersistentPreRunE, which skips config subcommands) so the
	// independent Load() call in cmd/config/show.go also honors the flags.
	_ = viper.BindPFlag("api-key", rootCmd.PersistentFlags().Lookup("api-key"))
	_ = viper.BindPFlag("api-url", rootCmd.PersistentFlags().Lookup("api-url"))
	_ = viper.BindPFlag("team-id", rootCmd.PersistentFlags().Lookup("team-id"))
	_ = viper.BindPFlag("tenant-id", rootCmd.PersistentFlags().Lookup("tenant-id"))
	_ = viper.BindPFlag("owner-id", rootCmd.PersistentFlags().Lookup("owner-id"))

	// Hide --json (replaced by --output json, kept for backward compat)
	rootCmd.PersistentFlags().MarkHidden("json")

	rootCmd.AddGroup(
		&cobra.Group{ID: "resources", Title: "Core Resources:"},
		&cobra.Group{ID: "monitoring", Title: "Monitoring:"},
		&cobra.Group{ID: "config", Title: "Configuration:"},
	)

	// Register commands
	configCmd := config.Cmd
	configCmd.GroupID = "config"
	rootCmd.AddCommand(configCmd)

	versionCmd := newVersionCmd()
	versionCmd.GroupID = "config"
	rootCmd.AddCommand(versionCmd)

	rootCmd.SetHelpCommandGroupID("config")
	rootCmd.SetCompletionCommandGroupID("config")

	SetupHelp(rootCmd)
}

// RegisterCommand adds a command to the root command with the given group ID.
// This is used by main.go to register resource commands without creating
// circular imports (since resource packages import cmd for APIClient/Output).
func RegisterCommand(c *cobra.Command, groupID string) {
	c.GroupID = groupID
	rootCmd.AddCommand(c)
}

// enablePager pages Formatter output and points cobra's stdout at the pager's
// follower so lines printed after a paged table stay below it.
func enablePager(root *cobra.Command) {
	if follower, paging := Output.EnablePager(); paging {
		root.SetOut(follower)
	}
}

// Execute runs the root command and then waits for the pager, if one started.
//
// When the command and the pager both succeed, it returns the --fields
// verdict for the whole invocation, taken after the pager has exited so any
// warning lines are readable.
func Execute() error {
	// A formatter left by an earlier in-process run must never contribute a
	// verdict to this one.
	Output = nil
	err := rootCmd.Execute()
	if Output == nil {
		return err
	}
	closeErr := Output.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return Output.CheckFields()
}

// Root returns the root command. Used by the schema command to walk the
// command tree.
func Root() *cobra.Command {
	return rootCmd
}
