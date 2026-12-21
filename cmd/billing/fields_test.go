package billing

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// fieldsANSIRE matches the SGR sequences output.NewWithWriter leaves in the
// buffer. Production strips them through the colour profile; a test that wants
// a cell rather than a substring has to strip them itself.
var fieldsANSIRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// fieldsRun is one command run in table or JSON mode with --fields applied
// through the Formatter, as the root command does.
type fieldsRun struct {
	stdout string
	stderr string
	err    error
	// verdict is what cmd.Execute would return for the selection after the
	// command finished. A leaf test running the command's own Execute has to
	// ask for it explicitly.
	verdict error
}

// runWithFields points the client at baseURL, installs a formatter with
// separate stdout and stderr buffers and the given selection, then runs the
// command built by newCmd with args.
func runWithFields(t *testing.T, baseURL string, jsonMode bool, fields []string, newCmd func() *cobra.Command, args ...string) fieldsRun {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd.APIClient = api.NewClient(baseURL, "test-key", "team-1", "", "", false)
	cmd.Output = output.NewWithWriter(&out, &errOut, jsonMode, false)
	cmd.Output.SetFields(fields)

	c := newCmd()
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs(args)
	err := c.Execute()
	return fieldsRun{
		stdout:  fieldsANSIRE.ReplaceAllString(out.String(), ""),
		stderr:  errOut.String(),
		err:     err,
		verdict: cmd.Output.CheckFields(),
	}
}

// fieldsLines returns stdout split into lines with surrounding space trimmed,
// so a heading is found by equality rather than by a substring that a table
// cell could also satisfy.
func fieldsLines(stdout string) []string {
	lines := strings.Split(stdout, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(l)
	}
	return lines
}

// fieldsTables returns every drawn table as rows of trimmed cells. A table
// starts at its rounded top border; row 0 of each table is its header row.
func fieldsTables(stdout string) [][][]string {
	var tables [][][]string
	for _, line := range strings.Split(stdout, "\n") {
		if strings.Contains(line, "╭") {
			tables = append(tables, nil)
			continue
		}
		if len(tables) == 0 || !strings.Contains(line, "│") {
			continue
		}
		parts := strings.Split(line, "│")
		if len(parts) < 3 {
			continue
		}
		parts = parts[1 : len(parts)-1]
		row := make([]string, len(parts))
		for i, p := range parts {
			row[i] = strings.TrimSpace(p)
		}
		tables[len(tables)-1] = append(tables[len(tables)-1], row)
	}
	return tables
}

// requireExit4 asserts that the selection verdict refuses the run as a
// validation failure.
func requireExit4(t *testing.T, verdict error) {
	t.Helper()
	require.Error(t, verdict, "a selection that matches nothing must be refused")
	var ve *apierrors.ValidationError
	require.True(t, errors.As(verdict, &ve), "the refusal must be a validation error, got %T", verdict)
	assert.Equal(t, 4, apierrors.ExitCodeFor(verdict))
}

// requireOneDocument decodes stdout as exactly one JSON object and returns it.
func requireOneDocument(t *testing.T, stdout string) map[string]interface{} {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(stdout))
	var doc map[string]interface{}
	require.NoError(t, dec.Decode(&doc), "stdout must be a JSON object")
	var extra interface{}
	assert.ErrorIs(t, dec.Decode(&extra), io.EOF, "stdout must hold one JSON document, not several")
	return doc
}

// TestPrHealthFieldsNarrowsSections proves billing vcs-pr-health narrows each
// of its two sections under --fields, prints a section heading only when that
// section draws something, and refuses a selection that matches nothing.
func TestPrHealthFieldsNarrowsSections(t *testing.T) {
	args := []string{"--source", "github", "--from", "2026-05-17", "--to", "2026-08-17"}

	t.Run("engineer only", func(t *testing.T) {
		srv, _ := prHealthServer(t, prHealthFixture)
		r := runWithFields(t, srv.URL, false, []string{"engineer"}, newVcsPrHealthCmd, args...)
		require.NoError(t, r.err)

		lines := fieldsLines(r.stdout)
		assert.NotContains(t, lines, "Totals", "the Totals section drew nothing, so its heading must not print")
		assert.Contains(t, lines, "By Engineer")

		tables := fieldsTables(r.stdout)
		require.Len(t, tables, 1, "only the By Engineer table may be drawn")
		assert.Equal(t, []string{"Engineer"}, tables[0][0])
		assert.Len(t, tables[0], 4, "one header row and three engineer rows")
		assert.NoError(t, r.verdict)
	})

	t.Run("name in both sections", func(t *testing.T) {
		srv, _ := prHealthServer(t, prHealthFixture)
		r := runWithFields(t, srv.URL, false, []string{"open prs"}, newVcsPrHealthCmd, args...)
		require.NoError(t, r.err)

		lines := fieldsLines(r.stdout)
		assert.Contains(t, lines, "Totals")
		assert.Contains(t, lines, "By Engineer")

		tables := fieldsTables(r.stdout)
		require.Len(t, tables, 2, "a header present in both sections selects in both")
		assert.Equal(t, []string{"Open PRs"}, tables[0][0])
		assert.Equal(t, []string{"Open PRs"}, tables[1][0])
		assert.NoError(t, r.verdict)
	})

	t.Run("empty engineers", func(t *testing.T) {
		srv, _ := prHealthServer(t, prHealthFixtureEmptyEngineers)
		r := runWithFields(t, srv.URL, false, []string{"engineer"}, newVcsPrHealthCmd, args...)
		require.NoError(t, r.err)

		lines := fieldsLines(r.stdout)
		assert.NotContains(t, lines, "Totals")
		assert.Contains(t, lines, "By Engineer")
		assert.Contains(t, lines, "No engineers are reported for this window.")
		assert.Empty(t, fieldsTables(r.stdout), "no table is drawn")
		assert.NoError(t, r.verdict, "an empty-state section still counts the header it would have drawn")
	})

	t.Run("nothing matches", func(t *testing.T) {
		srv, _ := prHealthServer(t, prHealthFixture)
		r := runWithFields(t, srv.URL, false, []string{"zzz"}, newVcsPrHealthCmd, args...)
		require.NoError(t, r.err)

		lines := fieldsLines(r.stdout)
		assert.NotContains(t, lines, "Totals")
		assert.NotContains(t, lines, "By Engineer")
		assert.Empty(t, fieldsTables(r.stdout), "no table is drawn")
		requireExit4(t, r.verdict)
	})

	t.Run("json keeps one document", func(t *testing.T) {
		srv, _ := prHealthServer(t, prHealthFixture)
		r := runWithFields(t, srv.URL, true, []string{"engineers"}, newVcsPrHealthCmd, args...)
		require.NoError(t, r.err)

		doc := requireOneDocument(t, r.stdout)
		assert.Len(t, doc, 1)
		assert.Contains(t, doc, "engineers")
		assert.NoError(t, r.verdict)
	})
}

// TestSeatsFieldsNarrowsColumns proves billing seats narrows its table to the
// selected columns, by header or by response key, and refuses a selection that
// matches nothing.
func TestSeatsFieldsNarrowsColumns(t *testing.T) {
	args := []string{"--from", "2026-08-01", "--to", "2026-08-22"}

	t.Run("headers", func(t *testing.T) {
		srv, _ := seatsServer(t, seatsFixtureTwoDays)
		r := runWithFields(t, srv.URL, false, []string{"date", "Pending Invites"}, newSeatsCmd, args...)
		require.NoError(t, r.err)

		tables := fieldsTables(r.stdout)
		require.Len(t, tables, 1)
		assert.Equal(t, []string{"Date", "Pending Invites"}, tables[0][0])
		assert.Len(t, tables[0], 3, "one header row and two day rows")
		assert.NoError(t, r.verdict)
	})

	t.Run("response key", func(t *testing.T) {
		srv, _ := seatsServer(t, seatsFixtureTwoDays)
		r := runWithFields(t, srv.URL, false, []string{"pendingInvites"}, newSeatsCmd, args...)
		require.NoError(t, r.err)

		tables := fieldsTables(r.stdout)
		require.Len(t, tables, 1)
		assert.Equal(t, []string{"Pending Invites"}, tables[0][0])
		assert.NoError(t, r.verdict)
	})

	t.Run("nothing matches", func(t *testing.T) {
		srv, _ := seatsServer(t, seatsFixtureTwoDays)
		r := runWithFields(t, srv.URL, false, []string{"zzz"}, newSeatsCmd, args...)
		require.NoError(t, r.err)

		assert.Empty(t, fieldsTables(r.stdout), "no table is drawn")
		requireExit4(t, r.verdict)
		assert.Contains(t, r.verdict.Error(), "Pending Invites", "the refusal names the available columns")
	})
}

// TestVcsPrsByOrgUnitFieldsNarrowsColumns proves billing vcs-prs-by-org-unit
// narrows its table to the selected columns and refuses a selection that
// matches nothing.
func TestVcsPrsByOrgUnitFieldsNarrowsColumns(t *testing.T) {
	args := []string{"--from", "2026-03-15", "--to", "2026-04-14", "--group-by", "orgUnit"}

	t.Run("header and key", func(t *testing.T) {
		srv, _ := byOrgUnitServer(t, byOrgUnitFixtureGrouped)
		r := runWithFields(t, srv.URL, false, []string{"org unit", "pullRequests"}, newVcsPrsByOrgUnitCmd, args...)
		require.NoError(t, r.err)

		tables := fieldsTables(r.stdout)
		require.Len(t, tables, 1)
		assert.Equal(t, []string{"Org Unit", "Pull Requests"}, tables[0][0])
		assert.Len(t, tables[0], 5, "one header row and four grouped rows")
		assert.NoError(t, r.verdict)
	})

	t.Run("nothing matches", func(t *testing.T) {
		srv, _ := byOrgUnitServer(t, byOrgUnitFixtureGrouped)
		r := runWithFields(t, srv.URL, false, []string{"zzz"}, newVcsPrsByOrgUnitCmd, args...)
		require.NoError(t, r.err)

		assert.Empty(t, fieldsTables(r.stdout), "no table is drawn")
		requireExit4(t, r.verdict)
	})
}
