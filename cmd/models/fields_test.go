package models

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	"github.com/revenium/revenium-cli/internal/output"
)

// fieldsSGR matches the colour sequences lipgloss writes into a test buffer.
var fieldsSGR = regexp.MustCompile("\x1b\\[[0-9;]*m")

// fieldsTableRows parses the one table drawn in out into rows of trimmed
// cells, header row first.
func fieldsTableRows(out string) [][]string {
	var rows [][]string
	for _, line := range strings.Split(fieldsSGR.ReplaceAllString(out, ""), "\n") {
		if !strings.Contains(line, "│") {
			continue
		}
		parts := strings.Split(line, "│")
		cells := make([]string, 0, len(parts))
		for _, p := range parts[1 : len(parts)-1] {
			cells = append(cells, strings.TrimSpace(p))
		}
		rows = append(rows, cells)
	}
	return rows
}

// runPricingCoverageWithFields runs `models pricing coverage model-1` against
// a stub, under a formatter carrying the --fields list, and returns stdout and
// the invocation's field verdict.
func runPricingCoverageWithFields(t *testing.T, jsonMode bool, fields ...string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "GET", r.Method)
		assert.Equal(t, "/v2/api/sources/ai/models/model-1/pricing/coverage", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"hasAudioPricing": true,
			"hasCharacterPricing": false,
			"hasCreditsPricing": true,
			"hasImagePricing": false,
			"hasTokenPricing": true,
			"hasVideoPricing": false,
			"_links": {}
		}`)
	}))
	t.Cleanup(srv.Close)

	var out, errOut bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&out, &errOut, jsonMode, false)
	cmd.Output.SetFields(fields)

	c := newPricingCoverageCmd()
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs([]string{"model-1"})
	require.NoError(t, c.Execute())
	return out.String(), cmd.Output.CheckFields()
}

// TestPricingCoverageFieldsSelectsRows proves a response key selects its own
// row of the coverage table, and the same key alone under --json.
func TestPricingCoverageFieldsSelectsRows(t *testing.T) {
	out, verdict := runPricingCoverageWithFields(t, false, "hasTokenPricing")
	require.NoError(t, verdict)
	assert.Equal(t, [][]string{{"Field", "Value"}, {"hasTokenPricing", "true"}}, fieldsTableRows(out))

	out, verdict = runPricingCoverageWithFields(t, true, "hasTokenPricing")
	require.NoError(t, verdict)
	dec := json.NewDecoder(strings.NewReader(out))
	var doc map[string]interface{}
	require.NoError(t, dec.Decode(&doc))
	assert.Equal(t, map[string]interface{}{"hasTokenPricing": true}, doc)
	var extra interface{}
	assert.ErrorIs(t, dec.Decode(&extra), io.EOF, "exactly one JSON document: %q", out)
}
