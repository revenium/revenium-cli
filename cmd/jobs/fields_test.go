package jobs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

// runWithFields executes c with args under a fresh formatter carrying the
// --fields list, and returns stdout, stderr and the invocation's field verdict.
// The leaf command's own Execute never takes that verdict, so this helper calls
// CheckFields itself, as cmd.Execute does.
func runWithFields(t *testing.T, c *cobra.Command, args []string, jsonMode bool, fields ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd.Output = output.NewWithWriter(&out, &errOut, jsonMode, false)
	cmd.Output.SetFields(fields)
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs(args)
	require.NoError(t, c.Execute())
	return out.String(), errOut.String(), cmd.Output.CheckFields()
}

// drawnFieldTables parses every table drawn in out, with colour sequences
// stripped. A line holding `╭` starts a new table and each line holding `│`
// becomes one row of trimmed cells; row 0 of each table is its header row.
func drawnFieldTables(out string) [][][]string {
	var tables [][][]string
	for _, line := range strings.Split(ansiRE.ReplaceAllString(out, ""), "\n") {
		if strings.Contains(line, "╭") {
			tables = append(tables, nil)
			continue
		}
		if len(tables) == 0 || !strings.Contains(line, "│") {
			continue
		}
		parts := strings.Split(line, "│")
		if len(parts) >= 2 {
			parts = parts[1 : len(parts)-1]
		}
		row := make([]string, len(parts))
		for i, p := range parts {
			row[i] = strings.TrimSpace(p)
		}
		tables[len(tables)-1] = append(tables[len(tables)-1], row)
	}
	return tables
}

// hasLine reports whether out holds a line equal to want once colour
// sequences and surrounding spaces are removed. Section headings are whole
// lines, so this tells a heading apart from a table cell with the same text.
func hasLine(out, want string) bool {
	for _, line := range strings.Split(ansiRE.ReplaceAllString(out, ""), "\n") {
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
}

// singleJSONDocument decodes out as exactly one JSON object and fails the test
// when anything but white space follows it.
func singleJSONDocument(t *testing.T, out string) map[string]interface{} {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(out))
	var doc map[string]interface{}
	require.NoError(t, dec.Decode(&doc), "output must be one JSON document: %q", out)
	var extra interface{}
	assert.ErrorIs(t, dec.Decode(&extra), io.EOF, "output must hold exactly one JSON document: %q", out)
	return doc
}

// keysOf returns the top-level keys of doc.
func keysOf(doc map[string]interface{}) []string {
	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	return keys
}

// roiSummaryFieldsFixture carries both sections: a summary block and two job
// types.
const roiSummaryFieldsFixture = `{
	"period":{"start":"2025-09-01","end":"2025-09-30"},
	"byJobType":[
		{"jobType":"loan-processing","totalJobs":120,"totalCost":450.5,"totalValue":9000,
		 "averageValue":75,"costPerConversion":10.73,"roi":1897.78,"successRate":91.25},
		{"jobType":"claims-triage","totalJobs":80,"totalCost":220,"totalValue":4000,
		 "averageValue":50,"costPerConversion":8.8,"roi":1718.18,"successRate":88.5}
	],
	"summary":{"totalJobTypes":2,"totalJobs":200,"totalCost":670.5,
		"totalValue":13000,"overallROI":1839.19}
}`

// runROISummaryWithFields runs `jobs roi-summary` against an analytics stub
// serving body. The platform base URL is unroutable, so a request that missed
// the host swap fails instead of reaching a real host.
func runROISummaryWithFields(t *testing.T, body string, jsonMode bool, fields ...string) (string, string, error) {
	t.Helper()
	analytics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "GET", r.Method)
		assert.Equal(t, "/api/v2/analytics/jobs/roi-summary", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(analytics.Close)

	cmd.APIClient = api.NewClient("http://platform.invalid", "test-key", "test-team", "test-tenant", "", false)
	cmd.APIClient.AnalyticsBaseURL = analytics.URL
	return runWithFields(t, newROISummaryCmd(), []string{}, jsonMode, fields...)
}

// TestROISummaryFieldsNarrowsSections proves each section of roi-summary
// prints its heading only when the selection leaves it something to draw.
func TestROISummaryFieldsNarrowsSections(t *testing.T) {
	t.Run("a By Job Type column keeps that section alone", func(t *testing.T) {
		out, _, verdict := runROISummaryWithFields(t, roiSummaryFieldsFixture, false, "jobType")
		require.NoError(t, verdict)
		assert.False(t, hasLine(out, "Summary"), "the Summary heading must not print: %q", out)
		assert.True(t, hasLine(out, "By Job Type"), "the By Job Type heading must print: %q", out)
		tables := drawnFieldTables(out)
		require.Len(t, tables, 1, "exactly one table must be drawn: %q", out)
		assert.Equal(t, []string{"Job Type"}, tables[0][0])
		assert.Equal(t, [][]string{{"claims-triage"}, {"loan-processing"}}, tables[0][1:])
	})

	t.Run("a nested summary field selects nothing in either mode", func(t *testing.T) {
		out, _, verdict := runROISummaryWithFields(t, roiSummaryFieldsFixture, false, "overallROI")
		assert.False(t, hasLine(out, "Summary"), "the Summary heading must not print: %q", out)
		assert.False(t, hasLine(out, "By Job Type"), "the By Job Type heading must not print: %q", out)
		assert.Empty(t, drawnFieldTables(out), "no table may be drawn: %q", out)
		require.Error(t, verdict)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(verdict))

		out, _, verdict = runROISummaryWithFields(t, roiSummaryFieldsFixture, true, "overallROI")
		assert.Empty(t, strings.TrimSpace(out), "no document may be written: %q", out)
		require.Error(t, verdict)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(verdict))
	})

	t.Run("a top-level Summary row key keeps that row alone", func(t *testing.T) {
		out, _, verdict := runROISummaryWithFields(t, roiSummaryFieldsFixture, false, "period")
		require.NoError(t, verdict)
		assert.True(t, hasLine(out, "Summary"), "the Summary heading must print: %q", out)
		assert.False(t, hasLine(out, "By Job Type"), "the By Job Type heading must not print: %q", out)
		tables := drawnFieldTables(out)
		require.Len(t, tables, 1, "exactly one table must be drawn: %q", out)
		assert.Equal(t, []string{"Metric", "Value"}, tables[0][0])
		assert.Equal(t, [][]string{{"Period", "2025-09-01 → 2025-09-30"}}, tables[0][1:])

		out, _, verdict = runROISummaryWithFields(t, roiSummaryFieldsFixture, true, "period")
		require.NoError(t, verdict)
		assert.ElementsMatch(t, []string{"period"}, keysOf(singleJSONDocument(t, out)))
	})

	t.Run("a By Job Type column keeps that column and no Summary row", func(t *testing.T) {
		out, _, verdict := runROISummaryWithFields(t, roiSummaryFieldsFixture, false, "totalCost")
		require.NoError(t, verdict)
		assert.False(t, hasLine(out, "Summary"), "the Summary heading must not print: %q", out)
		assert.True(t, hasLine(out, "By Job Type"), "the By Job Type heading must print: %q", out)
		tables := drawnFieldTables(out)
		require.Len(t, tables, 1, "only the By Job Type table may be drawn: %q", out)
		assert.Equal(t, []string{"Total Cost"}, tables[0][0],
			"the By Job Type table keeps only its Total Cost column")
	})

	t.Run("an empty By Job Type prints its empty state only when its headers match", func(t *testing.T) {
		const empty = `{"period":{"start":"2025-09-01","end":"2025-09-30"},"byJobType":[],
			"summary":{"totalJobTypes":0,"totalJobs":0,"totalCost":0,"totalValue":0,"overallROI":0}}`
		out, _, verdict := runROISummaryWithFields(t, empty, false, "jobType")
		require.NoError(t, verdict)
		assert.True(t, hasLine(out, "By Job Type"), "out: %q", out)
		assert.Contains(t, out, "No job types are reported for this period.")

		out, _, verdict = runROISummaryWithFields(t, empty, false, "period")
		require.NoError(t, verdict)
		assert.False(t, hasLine(out, "By Job Type"), "out: %q", out)
		assert.NotContains(t, out, "No job types are reported for this period.")
	})

	t.Run("a name that matches nothing prints nothing and exits 4", func(t *testing.T) {
		out, _, verdict := runROISummaryWithFields(t, roiSummaryFieldsFixture, false, "zzz")
		assert.False(t, hasLine(out, "Summary"), "out: %q", out)
		assert.False(t, hasLine(out, "By Job Type"), "out: %q", out)
		assert.Empty(t, drawnFieldTables(out), "no table may be drawn: %q", out)
		require.Error(t, verdict)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(verdict))
	})

	t.Run("json keeps one document narrowed to the selected keys", func(t *testing.T) {
		out, _, verdict := runROISummaryWithFields(t, roiSummaryFieldsFixture, true, "byJobType")
		require.NoError(t, verdict)
		doc := singleJSONDocument(t, out)
		assert.ElementsMatch(t, []string{"byJobType"}, keysOf(doc))
	})
}

// runROIWithFields runs `jobs roi loan-app-1` against a stub serving
// roiFixture.
func runROIWithFields(t *testing.T, jsonMode bool, fields ...string) (string, string, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "GET", r.Method)
		assert.Equal(t, "/v2/api/jobs/loan-app-1/roi", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, roiFixture)
	}))
	t.Cleanup(srv.Close)

	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	return runWithFields(t, newROICmd(), []string{"loan-app-1"}, jsonMode, fields...)
}

// TestROIFieldsSelectsRows proves a row label and the response key it
// normalises to select the same row of the ROI table, and the same key in JSON.
func TestROIFieldsSelectsRows(t *testing.T) {
	byKey, _, verdict := runROIWithFields(t, false, "totalCost")
	require.NoError(t, verdict)
	byLabel, _, verdict := runROIWithFields(t, false, "Total Cost")
	require.NoError(t, verdict)
	assert.Equal(t, byKey, byLabel, "a label and its key must draw the same table")

	tables := drawnFieldTables(byKey)
	require.Len(t, tables, 1, "exactly one table must be drawn: %q", byKey)
	assert.Equal(t, []string{"Metric", "Value"}, tables[0][0])
	assert.Equal(t, [][]string{{"Total Cost", "$2.50"}}, tables[0][1:])

	out, _, verdict := runROIWithFields(t, true, "totalCost")
	require.NoError(t, verdict)
	doc := singleJSONDocument(t, out)
	assert.ElementsMatch(t, []string{"totalCost"}, keysOf(doc))

	// "Job ID" is drawn from agenticJobId but does not normalise to it, so the
	// label selects nothing in either mode.
	out, _, verdict = runROIWithFields(t, false, "Job ID")
	assert.Empty(t, drawnFieldTables(out), "no table may be drawn: %q", out)
	require.Error(t, verdict)
	assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(verdict))

	out, _, verdict = runROIWithFields(t, true, "Job ID")
	assert.Empty(t, strings.TrimSpace(out), "no document may be written: %q", out)
	require.Error(t, verdict)
	assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(verdict))

	// The key itself selects under --json only: no row carries it as its
	// label, and the table's refusal no longer offers the label that cannot
	// select.
	out, _, verdict = runROIWithFields(t, false, "agenticJobId")
	assert.Empty(t, drawnFieldTables(out), "no table may be drawn: %q", out)
	require.Error(t, verdict)
	assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(verdict))
	assert.NotContains(t, verdict.Error(), "Job ID")

	out, _, verdict = runROIWithFields(t, true, "agenticJobId")
	require.NoError(t, verdict)
	assert.ElementsMatch(t, []string{"agenticJobId"}, keysOf(singleJSONDocument(t, out)))
}

// runEconomicsGetWithFields runs `jobs types economics get acme-review`
// through the package-level command against a stub serving body.
func runEconomicsGetWithFields(t *testing.T, body string, jsonMode bool, fields ...string) (string, string, error) {
	t.Helper()
	serveEconomics(t, body)
	return runWithFields(t, Cmd, []string{"types", "economics", "get", "acme-review"}, jsonMode, fields...)
}

// TestEconomicsGetFieldsNarrowsSections proves each of the four economics
// sections prints its heading, and its empty-state sentence, only when the
// selection leaves that section something to draw.
func TestEconomicsGetFieldsNarrowsSections(t *testing.T) {
	headings := []string{"Contract", "Metrics", "Dimensions", "Current Baseline"}
	printed := func(out string) []string {
		var got []string
		for _, h := range headings {
			if hasLine(out, h) {
				got = append(got, h)
			}
		}
		return got
	}

	t.Run("a Contract row key keeps the Contract section alone", func(t *testing.T) {
		out, _, verdict := runEconomicsGetWithFields(t, economicsSectionsBody, false, "jobType")
		require.NoError(t, verdict)
		assert.Equal(t, []string{"Contract"}, printed(out))
		tables := drawnFieldTables(out)
		require.Len(t, tables, 1, "exactly one table must be drawn: %q", out)
		assert.Equal(t, []string{"Setting", "Value"}, tables[0][0])
		assert.Equal(t, [][]string{{"Job Type", "acme-review"}}, tables[0][1:])
	})

	t.Run("a column both list sections carry narrows each of them", func(t *testing.T) {
		out, _, verdict := runEconomicsGetWithFields(t, economicsSectionsBody, false, "key")
		require.NoError(t, verdict)
		assert.Equal(t, []string{"Metrics", "Dimensions"}, printed(out))
		tables := drawnFieldTables(out)
		require.Len(t, tables, 2, "two tables must be drawn: %q", out)
		assert.Equal(t, [][]string{{"Key"}, {"documents-reviewed"}, {"review-accuracy"}}, tables[0])
		assert.Equal(t, [][]string{{"Key"}, {"region"}}, tables[1])
	})

	// Every Current Baseline row comes from the nested currentBaseline object,
	// so none of its fields is a top-level key: each exits 4 in both modes,
	// whether a baseline is declared or not.
	for _, body := range []struct{ name, body string }{
		{"with a baseline declared", economicsSectionsBody},
		{"with no baseline declared", economicsEmptyBody},
	} {
		for _, name := range []string{"costPerUnit", "version"} {
			t.Run("a nested baseline field selects nothing in either mode "+body.name+" ("+name+")", func(t *testing.T) {
				out, _, verdict := runEconomicsGetWithFields(t, body.body, false, name)
				assert.Empty(t, printed(out), "out: %q", out)
				assert.Empty(t, drawnFieldTables(out), "no table may be drawn: %q", out)
				require.Error(t, verdict)
				assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(verdict))

				out, _, verdict = runEconomicsGetWithFields(t, body.body, true, name)
				assert.Empty(t, strings.TrimSpace(out), "no document may be written: %q", out)
				require.Error(t, verdict)
				assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(verdict))
			})
		}
	}

	t.Run("an undeclared monetization row selects only when the key is present", func(t *testing.T) {
		// economicsEmptyBody carries "monetization": null, a top-level key.
		out, _, verdict := runEconomicsGetWithFields(t, economicsEmptyBody, false, "monetization")
		require.NoError(t, verdict)
		assert.Equal(t, []string{"Contract"}, printed(out))
		tables := drawnFieldTables(out)
		require.Len(t, tables, 1, "exactly one table must be drawn: %q", out)
		assert.Equal(t, [][]string{{"Monetization", "not declared"}}, tables[0][1:])

		out, _, verdict = runEconomicsGetWithFields(t, economicsEmptyBody, true, "monetization")
		require.NoError(t, verdict)
		assert.ElementsMatch(t, []string{"monetization"}, keysOf(singleJSONDocument(t, out)))

		// With the key absent, the same row is drawn but no longer selects.
		absent := strings.Replace(economicsEmptyBody, `"monetization": null,`, "", 1)
		require.NotEqual(t, economicsEmptyBody, absent, "the fixture must have lost its monetization key")
		out, _, verdict = runEconomicsGetWithFields(t, absent, false, "monetization")
		assert.Empty(t, drawnFieldTables(out), "no table may be drawn: %q", out)
		require.Error(t, verdict)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(verdict))

		out, _, verdict = runEconomicsGetWithFields(t, absent, true, "monetization")
		assert.Empty(t, strings.TrimSpace(out), "no document may be written: %q", out)
		require.Error(t, verdict)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(verdict))
	})

	t.Run("an empty-state sentence prints only when its section's headers match", func(t *testing.T) {
		out, _, verdict := runEconomicsGetWithFields(t, economicsEmptyBody, false, "key")
		require.NoError(t, verdict)
		assert.Equal(t, []string{"Metrics", "Dimensions"}, printed(out))
		assert.Contains(t, out, "No metrics are declared for this job type.")
		assert.Contains(t, out, "No dimensions are declared for this job type.")
		assert.NotContains(t, out, "No baseline version has been declared yet.")
		assert.Empty(t, drawnFieldTables(out), "no table may be drawn: %q", out)

		out, _, verdict = runEconomicsGetWithFields(t, economicsEmptyBody, false, "jobType")
		require.NoError(t, verdict)
		assert.Equal(t, []string{"Contract"}, printed(out))
		assert.NotContains(t, out, "No metrics are declared for this job type.")
		assert.NotContains(t, out, "No dimensions are declared for this job type.")
		assert.NotContains(t, out, "No baseline version has been declared yet.")
	})

	t.Run("a name that matches nothing prints no heading and exits 4", func(t *testing.T) {
		out, _, verdict := runEconomicsGetWithFields(t, economicsSectionsBody, false, "zzz")
		assert.Empty(t, printed(out), "out: %q", out)
		assert.Empty(t, drawnFieldTables(out), "no table may be drawn: %q", out)
		require.Error(t, verdict)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(verdict))
	})

	t.Run("json keeps one document narrowed to the selected keys", func(t *testing.T) {
		out, _, verdict := runEconomicsGetWithFields(t, economicsSectionsBody, true, "jobType", "metrics")
		require.NoError(t, verdict)
		doc := singleJSONDocument(t, out)
		assert.ElementsMatch(t, []string{"jobType", "metrics"}, keysOf(doc))
	})
}
