package metrics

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

// oneJSONDocument decodes out as exactly one JSON object.
func oneJSONDocument(t *testing.T, out string) map[string]interface{} {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(out))
	var doc map[string]interface{}
	require.NoError(t, dec.Decode(&doc), "output must be one JSON document: %q", out)
	var extra interface{}
	assert.ErrorIs(t, dec.Decode(&extra), io.EOF, "output must hold exactly one JSON document: %q", out)
	return doc
}

// runCompletionsWithFields runs `metrics completions <args>` against a stub
// that serves body at wantPath, under a formatter carrying the --fields list,
// and returns stdout and the invocation's field verdict.
func runCompletionsWithFields(t *testing.T, wantPath, body string, args []string, jsonMode bool, fields ...string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "GET", r.Method)
		assert.Equal(t, wantPath, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)

	var out, errOut bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&out, &errOut, jsonMode, false)
	cmd.Output.SetFields(fields)

	c := newCompletionsCmd()
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs(args)
	require.NoError(t, c.Execute())
	return out.String(), cmd.Output.CheckFields()
}

// TestCompletionsPromptsFieldsSelectsRows proves a response key and the row
// label it normalises to select the same row of the prompts table, and the
// key alone under --json.
func TestCompletionsPromptsFieldsSelectsRows(t *testing.T) {
	const path = "/v2/api/sources/metrics/ai/completions/txn-1/prompts"
	const body = `{"systemPrompt":"s","inputMessages":"i","outputResponse":"o","promptsTruncated":false}`
	args := []string{"prompts", "txn-1"}

	byKey, verdict := runCompletionsWithFields(t, path, body, args, false, "systemPrompt")
	require.NoError(t, verdict)
	assert.Equal(t, [][]string{{"Field", "Value"}, {"System Prompt", "s"}}, fieldsTableRows(byKey))

	byLabel, verdict := runCompletionsWithFields(t, path, body, args, false, "System Prompt")
	require.NoError(t, verdict)
	assert.Equal(t, byKey, byLabel, "a label and its key must draw the same table")

	out, verdict := runCompletionsWithFields(t, path, body, args, true, "systemPrompt")
	require.NoError(t, verdict)
	assert.Equal(t, map[string]interface{}{"systemPrompt": "s"}, oneJSONDocument(t, out))
}

// TestCompletionsReferenceDataFieldsSelectsRows proves a response key selects
// its row of the reference-data table, and the key alone under --json.
func TestCompletionsReferenceDataFieldsSelectsRows(t *testing.T) {
	const path = "/v2/api/sources/metrics/ai/completions/reference-data"
	const body = `{"traceTypes":["a","b"],"stopReasons":["x"]}`
	args := []string{"reference-data"}

	out, verdict := runCompletionsWithFields(t, path, body, args, false, "traceTypes")
	require.NoError(t, verdict)
	assert.Equal(t, [][]string{{"Field", "Value"}, {"Trace Types", "a, b"}}, fieldsTableRows(out))

	out, verdict = runCompletionsWithFields(t, path, body, args, true, "stopReasons")
	require.NoError(t, verdict)
	assert.Equal(t, map[string]interface{}{"stopReasons": []interface{}{"x"}}, oneJSONDocument(t, out))
}
