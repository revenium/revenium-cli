package metrics

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// liveTraceDetailJSON is a verbatim trace detail response from the dev
// platform, with the team id in the self link redacted.
const liveTraceDetailJSON = `{
  "_links": {
    "self": {
      "href": "/profitstream/v2/api/sources/metrics/ai/traces/20261002_021228_a0bfe9?teamId=<team>"
    }
  },
  "id": "20261002_021228_a0bfe9",
  "resourceType": "ai.trace.detail",
  "label": "20261002_021228_a0bfe9",
  "created": null,
  "updated": null,
  "traceTypes": [
    "uncategorized"
  ],
  "operationTypes": [
    "CHAT",
    "GUARDRAIL",
    "OTHER"
  ],
  "traceName": null,
  "agent": "Hermes",
  "squadId": "20261002_021228_a0bfe9",
  "startTime": "2026-10-02T02:12:37Z",
  "endTime": "2026-10-02T02:13:04Z",
  "traceDuration": 27000,
  "totalDurationSum": 54498,
  "transactionCount": 3,
  "errorCount": 0,
  "models": [
    "gpt-4o-mini"
  ],
  "providers": [
    "openai-api"
  ],
  "inputTokens": 18554,
  "outputTokens": 22,
  "totalTokens": 18576,
  "totalCost": 0.002796,
  "environment": "cli",
  "status": "SUCCESS",
  "taskTypes": [
    "aux_title_generation",
    "dispatch_subagent"
  ],
  "timeToFirstToken": null,
  "subscriberEmail": null,
  "organizationName": "UNCLASSIFIED",
  "productName": "Default AI Product",
  "topModelsByCost": [
    {
      "name": "gpt-4o-mini",
      "value": 0.002796,
      "percentage": 100
    }
  ],
  "topProvidersByCost": [
    {
      "name": "openai-api",
      "value": 0.002796,
      "percentage": 100
    }
  ],
  "topTaskTypesByDuration": [
    {
      "name": "dispatch_subagent",
      "value": 54498,
      "percentage": 100
    },
    {
      "name": "aux_title_generation",
      "value": 0,
      "percentage": 0
    }
  ]
}`

// liveTraceDetail404JSON is the dev platform's verbatim answer for a trace id
// that names no trace.
const liveTraceDetail404JSON = `{
  "status": 404,
  "error": "Not Found",
  "message": "Trace not found for id: no-such-trace-probe38",
  "path": "/profitstream/v2/api/sources/metrics/ai/traces/no-such-trace-probe38",
  "details": {
    "error": "Trace not found for id: no-such-trace-probe38"
  }
}`

// liveTraceDetailID is the id the detail capture carries.
const liveTraceDetailID = "20261002_021228_a0bfe9"

// traceDetailStub answers every request with one status and body, and records
// each request's decoded and escaped path.
type traceDetailStub struct {
	mu           sync.Mutex
	status       int
	body         string
	paths        []string
	escapedPaths []string
}

func newTraceDetailStub(t *testing.T, status int, body string) (*traceDetailStub, *httptest.Server) {
	t.Helper()
	s := &traceDetailStub{status: status, body: body}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.escapedPaths = append(s.escapedPaths, r.URL.EscapedPath())
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.body))
	}))
	t.Cleanup(srv.Close)
	return s, srv
}

func (s *traceDetailStub) recordedPaths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

func (s *traceDetailStub) recordedEscapedPaths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.escapedPaths...)
}

// runTracesGet runs `metrics traces get` with args against srv. viaParent runs
// it through `metrics traces`, so the registration is exercised too.
func runTracesGet(t *testing.T, srv *httptest.Server, jsonMode bool, viaParent bool, args ...string) (string, string, error) {
	t.Helper()
	prevClient, prevOutput := cmd.APIClient, cmd.Output
	t.Cleanup(func() { cmd.APIClient, cmd.Output = prevClient, prevOutput })

	var out, errOut bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&out, &errOut, jsonMode, false)

	c := newTracesGetCmd()
	if viaParent {
		c = newTracesCmd()
		args = append([]string{"get"}, args...)
	}
	c.SilenceUsage = true
	c.SilenceErrors = true
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs(args)
	err := c.Execute()
	return out.String(), errOut.String(), err
}

// traceDetailWith returns the detail capture with changes applied, re-encoded.
func traceDetailWith(t *testing.T, changes map[string]interface{}) string {
	t.Helper()
	var m map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(liveTraceDetailJSON), &m))
	for k, v := range changes {
		m[k] = v
	}
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return string(b)
}

// traceDetailTable returns the header cells and the data rows of a rendered
// key/value table, without the renderer's colour codes, keyed by the label.
func traceDetailTable(t *testing.T, stdout string) ([]string, map[string]string) {
	t.Helper()
	var header []string
	rows := map[string]string{}
	for _, line := range strings.Split(sgr.ReplaceAllString(stdout, ""), "\n") {
		if !strings.HasPrefix(line, "│") {
			continue
		}
		parts := strings.Split(strings.Trim(line, "│"), "│")
		require.Len(t, parts, 2, "row: %q", line)
		label, value := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		if header == nil {
			header = []string{label, value}
			continue
		}
		rows[label] = value
	}
	return header, rows
}

// requireTraceNotFound asserts err is a 404-shaped API error (exit 3) and
// nothing reached stdout.
func requireTraceNotFound(t *testing.T, stdout string, err error) {
	t.Helper()
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitNotFound, apierrors.ExitCodeFor(err))
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
	assert.Equal(t, http.StatusNotFound, apiErr.StatusCode)
	assert.Empty(t, stdout)
}

// TestTracesGet reads the captured detail through `metrics traces get` and
// checks the one request and the key/value rows.
func TestTracesGet(t *testing.T) {
	setWindow(t, "", "")
	stub, srv := newTraceDetailStub(t, http.StatusOK, liveTraceDetailJSON)
	stdout, _, err := runTracesGet(t, srv, false, true, liveTraceDetailID)
	require.NoError(t, err)
	assert.Equal(t, []string{"/v2/api/sources/metrics/ai/traces/" + liveTraceDetailID}, stub.recordedPaths())

	header, rows := traceDetailTable(t, stdout)
	assert.Equal(t, []string{"Field", "Value"}, header)
	for label, want := range map[string]string{
		"ID":                 liveTraceDetailID,
		"Status":             "SUCCESS",
		"Start Time":         "2026-10-02 02:12:37 UTC",
		"Agent":              "Hermes",
		"Models":             "gpt-4o-mini",
		"Total Tokens":       "18,576",
		"Trace Duration":     "27.00s",
		"Organization Name":  "UNCLASSIFIED",
		"Top Models By Cost": "gpt-4o-mini (100%)",
	} {
		got, ok := rows[label]
		require.True(t, ok, "row %q missing from:\n%s", label, stdout)
		assert.Equal(t, want, got, "row %q", label)
	}
}

// TestTracesGetJSON: --json prints the one detail object as the server sent it.
func TestTracesGetJSON(t *testing.T) {
	setWindow(t, "", "")
	_, srv := newTraceDetailStub(t, http.StatusOK, liveTraceDetailJSON)
	stdout, _, err := runTracesGet(t, srv, true, true, liveTraceDetailID)
	require.NoError(t, err)
	var got, want map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
	require.NoError(t, json.Unmarshal([]byte(liveTraceDetailJSON), &want))
	assert.Equal(t, want, got)
}

// TestTracesGetEchoCheck: a 200 that is not an object carrying the argument as
// its id is not this trace, so it exits 3 with nothing printed.
func TestTracesGetEchoCheck(t *testing.T) {
	setWindow(t, "", "")
	for _, tc := range []struct{ name, body string }{
		{"aggregate object without id", `{"availableOperationTypes":[],"averageCost":0}`},
		{"object with another id", traceDetailWith(t, map[string]interface{}{"id": liveTraceDetailID + "-other"})},
		{"array", `[{"name":"x","value":1}]`},
	} {
		for _, jsonMode := range []bool{false, true} {
			name := tc.name + " table"
			if jsonMode {
				name = tc.name + " json"
			}
			t.Run(name, func(t *testing.T) {
				_, srv := newTraceDetailStub(t, http.StatusOK, tc.body)
				stdout, _, err := runTracesGet(t, srv, jsonMode, true, liveTraceDetailID)
				requireTraceNotFound(t, stdout, err)
			})
		}
	}
}

// TestTracesGetHelpListsRefusals: the help names the list's ID column as the
// source of the argument, and lists every id shape get refuses.
func TestTracesGetHelpListsRefusals(t *testing.T) {
	long := newTracesGetCmd().Long
	for _, want := range []string{"the ID column", ". or ..", "../", "..\\"} {
		assert.Contains(t, long, want)
	}
}

// TestTracesGetRefused: every argument get cannot send, and any window, is
// refused with exit 4 before a request is made.
func TestTracesGetRefused(t *testing.T) {
	controlArgs := map[string]bool{"a\x1bb": true, "a\u009bb": true, "a\xffb": true}
	namesListRoute := map[string]bool{"a/b": true, "a?b": true, "a%2Fb": true, "../x": true, ".": true, "..": true}
	for _, arg := range []string{
		"", "   ", "a\x1bb", "a\u009bb", "a\xffb", "a/b", "a?b", "a&b", "a#b", "a%2Fb", "../x", "..\\x", ".", "..",
	} {
		t.Run(strconv.Quote(arg), func(t *testing.T) {
			setWindow(t, "", "")
			stub, srv := newTraceDetailStub(t, http.StatusOK, liveTraceDetailJSON)
			stdout, _, err := runTracesGet(t, srv, true, true, arg)
			valErr := requireTraceRefused(t, stub, stdout, err)
			if namesListRoute[arg] {
				assert.Contains(t, valErr.Message, "revenium metrics traces --trace-id")
			}
			if controlArgs[arg] {
				assert.NotContains(t, valErr.Message, arg, "a control refusal does not echo the argument")
			}
		})
	}
	for _, tc := range []struct{ name, from, to string }{
		{"from", "2026-09-01T00:00:00Z", ""},
		{"to", "", "2026-09-26T00:00:00Z"},
	} {
		t.Run("window "+tc.name, func(t *testing.T) {
			setWindow(t, tc.from, tc.to)
			stub, srv := newTraceDetailStub(t, http.StatusOK, liveTraceDetailJSON)
			stdout, _, err := runTracesGet(t, srv, false, true, liveTraceDetailID)
			valErr := requireTraceRefused(t, stub, stdout, err)
			assert.Contains(t, valErr.Message, "--from")
		})
	}
}

// requireTraceRefused asserts err is a validation refusal (exit 4) made
// before any request, with nothing on stdout.
func requireTraceRefused(t *testing.T, stub *traceDetailStub, stdout string, err error) *apierrors.ValidationError {
	t.Helper()
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
	var valErr *apierrors.ValidationError
	require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
	assert.Empty(t, stub.recordedPaths(), "refused before any request")
	assert.Empty(t, stdout)
	return valErr
}

// TestTracesGetNotFound: the server's 404 for an unknown id exits 3 with
// nothing on stdout.
func TestTracesGetNotFound(t *testing.T) {
	setWindow(t, "", "")
	for _, jsonMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%v", jsonMode), func(t *testing.T) {
			_, srv := newTraceDetailStub(t, http.StatusNotFound, liveTraceDetail404JSON)
			stdout, _, err := runTracesGet(t, srv, jsonMode, true, "no-such-trace-probe38")
			requireTraceNotFound(t, stdout, err)
		})
	}
}

// TestTracesGetPathEscape: an id with a space is sent escaped as one path
// segment, and a trace whose id holds a space prints.
func TestTracesGetPathEscape(t *testing.T) {
	setWindow(t, "", "")
	stub, srv := newTraceDetailStub(t, http.StatusNotFound, liveTraceDetail404JSON)
	stdout, _, err := runTracesGet(t, srv, false, true, "a b")
	requireTraceNotFound(t, stdout, err)
	escaped := stub.recordedEscapedPaths()
	require.Len(t, escaped, 1)
	assert.True(t, strings.HasSuffix(escaped[0], "/traces/a%20b"), "escaped path: %s", escaped[0])

	_, srv = newTraceDetailStub(t, http.StatusOK, traceDetailWith(t, map[string]interface{}{"id": "a b"}))
	stdout, _, err = runTracesGet(t, srv, false, true, "a b")
	require.NoError(t, err)
	_, rows := traceDetailTable(t, stdout)
	assert.Equal(t, "a b", rows["ID"])
}

// TestTracesGetControlCharsStripped: a server string cannot carry an escape
// sequence into the terminal, and --json keeps the value exactly.
func TestTracesGetControlCharsStripped(t *testing.T) {
	setWindow(t, "", "")
	const agent = "evil\x1b[31mred\x07"
	body := traceDetailWith(t, map[string]interface{}{"agent": agent})

	_, srv := newTraceDetailStub(t, http.StatusOK, body)
	stdout, _, err := runTracesGet(t, srv, false, true, liveTraceDetailID)
	require.NoError(t, err)
	// The renderer writes its own colour codes, so ESC is not asserted
	// absent everywhere: only that none follows the server's text.
	assert.Contains(t, stdout, "evil[31mred")
	assert.NotContains(t, stdout, "evil\x1b")
	assert.NotContains(t, stdout, "\x07")

	_, srv = newTraceDetailStub(t, http.StatusOK, body)
	stdout, _, err = runTracesGet(t, srv, true, true, liveTraceDetailID)
	require.NoError(t, err)
	var got map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
	assert.Equal(t, agent, got["agent"], "--json keeps the server's value")
}
