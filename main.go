// Package main is the entry point for the Revenium CLI.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/cmd/alerts"
	"github.com/revenium/revenium-cli/cmd/anomalies"
	"github.com/revenium/revenium-cli/cmd/billing"
	"github.com/revenium/revenium-cli/cmd/charts"
	"github.com/revenium/revenium-cli/cmd/credentials"
	"github.com/revenium/revenium-cli/cmd/guardrails"
	"github.com/revenium/revenium-cli/cmd/invoices"
	"github.com/revenium/revenium-cli/cmd/jobs"
	"github.com/revenium/revenium-cli/cmd/logs"
	"github.com/revenium/revenium-cli/cmd/meter"
	meteringelements "github.com/revenium/revenium-cli/cmd/metering-elements"
	"github.com/revenium/revenium-cli/cmd/metrics"
	"github.com/revenium/revenium-cli/cmd/models"
	"github.com/revenium/revenium-cli/cmd/organizations"
	periodcharges "github.com/revenium/revenium-cli/cmd/period-charges"
	"github.com/revenium/revenium-cli/cmd/products"
	"github.com/revenium/revenium-cli/cmd/refunds"
	"github.com/revenium/revenium-cli/cmd/sessions"
	"github.com/revenium/revenium-cli/cmd/skills"
	"github.com/revenium/revenium-cli/cmd/sources"
	"github.com/revenium/revenium-cli/cmd/squads"
	"github.com/revenium/revenium-cli/cmd/subscribers"
	"github.com/revenium/revenium-cli/cmd/subscriptions"
	"github.com/revenium/revenium-cli/cmd/teams"
	"github.com/revenium/revenium-cli/cmd/tenants"
	"github.com/revenium/revenium-cli/cmd/tools"
	"github.com/revenium/revenium-cli/cmd/users"
	"github.com/revenium/revenium-cli/cmd/workspaces"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

func init() {
	// Register resource commands here to avoid circular imports.
	// Resource packages (cmd/sources, etc.) import cmd for APIClient/Output,
	// so cmd/root.go cannot import them directly.
	cmd.RegisterCommand(sources.Cmd, "resources")
	cmd.RegisterCommand(models.Cmd, "resources")
	cmd.RegisterCommand(organizations.Cmd, "resources")
	cmd.RegisterCommand(subscribers.Cmd, "resources")
	cmd.RegisterCommand(subscriptions.Cmd, "resources")
	cmd.RegisterCommand(products.Cmd, "resources")
	cmd.RegisterCommand(tools.Cmd, "resources")
	cmd.RegisterCommand(teams.Cmd, "resources")
	cmd.RegisterCommand(users.Cmd, "resources")
	cmd.RegisterCommand(anomalies.Cmd, "resources")
	cmd.RegisterCommand(alerts.Cmd, "resources")
	cmd.RegisterCommand(credentials.Cmd, "resources")
	cmd.RegisterCommand(charts.Cmd, "resources")
	cmd.RegisterCommand(jobs.Cmd, "resources")
	cmd.RegisterCommand(guardrails.Cmd, "resources")
	cmd.RegisterCommand(billing.Cmd, "resources")
	cmd.RegisterCommand(invoices.Cmd, "resources")
	cmd.RegisterCommand(refunds.Cmd, "resources")
	cmd.RegisterCommand(periodcharges.Cmd, "resources")
	cmd.RegisterCommand(workspaces.Cmd, "resources")
	cmd.RegisterCommand(tenants.Cmd, "resources")
	cmd.RegisterCommand(meteringelements.Cmd, "resources")
	cmd.RegisterCommand(meter.Cmd, "monitoring")
	cmd.RegisterCommand(metrics.Cmd, "monitoring")
	cmd.RegisterCommand(squads.Cmd, "monitoring")
	cmd.RegisterCommand(skills.Cmd, "monitoring")
	cmd.RegisterCommand(sessions.Cmd, "monitoring")
	cmd.RegisterCommand(logs.Cmd, "monitoring")
}

// reportError renders a command error exactly once to stderr, either as the
// JSON error object (jsonMode) or as the styled text box, and returns the
// semantic exit code main() should exit with.
//
// The JSON message is always err.Error(), the whole wrapped chain, never the
// inner APIError's Message alone. A command that wraps an APIError with %w to
// add guidance (the 422 feature-flag hint on guardrails org-unit-group-preview,
// for one) keeps that guidance under --json, exactly as text mode always has
// (DIAG-03). The wrapped APIError still supplies the status, and 0 means the
// error did not come from an HTTP response. For a bare APIError, Error()
// returns Message, so its JSON bytes are unchanged. The object keeps exactly
// its three documented keys: error, status and exit_code.
func reportError(err error, jsonMode bool, stderr io.Writer) int {
	exitCode := apierrors.ExitCodeFor(err)
	if jsonMode {
		f := output.NewWithWriter(io.Discard, stderr, true, false)
		status := 0
		var apiErr *apierrors.APIError
		if errors.As(err, &apiErr) {
			status = apiErr.StatusCode
		}
		f.RenderJSONError(err.Error(), status, exitCode)
	} else {
		fmt.Fprintln(stderr, apierrors.RenderError(err.Error()))
	}
	return exitCode
}

func main() {
	if err := cmd.Execute(); err != nil {
		os.Exit(reportError(err, cmd.JSONMode(), os.Stderr))
	}
}
