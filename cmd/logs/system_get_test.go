package logs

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

// liveSystemLogDetailJSON is a verbatim System log detail response from the
// dev platform, with the team id and team label redacted.
const liveSystemLogDetailJSON = `{
  "_links": {
    "self": {
      "href": "/profitstream/v2/api/logs/system/internal/NzbXNnn"
    }
  },
  "id": "NzbXNnn",
  "resourceType": "log.system.internal",
  "label": "9630cc9c-2741-4a9e-9c07-32877299e41e",
  "created": "2026-09-18T06:49:09.021Z",
  "updated": null,
  "team": {
    "_links": {
      "self": {
        "href": "/profitstream/v2/api/organizations/<team>"
      }
    },
    "created": "2026-08-21T14:10:58.378Z",
    "id": "<team>",
    "label": "<team>",
    "resourceType": "organization",
    "updated": "2026-08-21T14:15:09.001Z"
  },
  "system": "REVENIUM",
  "status": "FAILURE",
  "operation": "AI_COMPLETION_METRIC_PROCESSING",
  "details": "Error processing AI completion metric, please contact Revenium support! (reference: cron_2a5fc45db571_20260918_004309-94674)",
  "suggestedAction": "An unexpected error occurred while processing this event. Contact Revenium support if this persists.",
  "provider": null
}`

// liveSystemLogDetailID is the id the detail capture carries.
const liveSystemLogDetailID = "NzbXNnn"

// liveSystemLogErrorsJSON holds verbatim dev platform error responses for the
// System log routes, keyed by probe, with the timestamp dropped: G02 answers
// an id the API cannot decode, G07 a decodable id this key cannot read, and
// P19 a list request with an unknown status.
const liveSystemLogErrorsJSON = `{
  "G02": {
    "status": 400,
    "error": "Bad Request",
    "message": "Failed to decode hashed Id: [noSuchLog39]",
    "path": "/profitstream/v2/api/logs/system/internal/noSuchLog39",
    "details": {
      "Decoding error": "Failed to decode hashed Id: [noSuchLog39]"
    }
  },
  "G07": {
    "status": 403,
    "error": "Forbidden",
    "message": "Access Denied",
    "path": "/profitstream/v2/api/logs/system/internal/drq6MZx",
    "details": {
      "error": "Access Denied"
    }
  },
  "P19": {
    "status": 400,
    "error": "Bad Request",
    "message": "Invalid request",
    "path": "/profitstream/v2/api/logs/system/internal",
    "details": {
      "error": "status must be one of INFO, SUCCESS, WARNING, FAILURE, RETRY"
    }
  }
}`

// liveErrorBody returns one keyed body of liveSystemLogErrorsJSON, re-encoded.
func liveErrorBody(t *testing.T, key string) string {
	t.Helper()
	var all map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(liveSystemLogErrorsJSON), &all))
	body, ok := all[key]
	require.True(t, ok, "no captured body %q", key)
	return string(body)
}

// systemLogDetailStub answers every request with one status and body, and
// records each request's decoded and escaped path.
type systemLogDetailStub struct {
	mu           sync.Mutex
	status       int
	body         string
	paths        []string
	escapedPaths []string
}

func newSystemLogDetailStub(t *testing.T, status int, body string) (*systemLogDetailStub, *httptest.Server) {
	t.Helper()
	s := &systemLogDetailStub{status: status, body: body}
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

func (s *systemLogDetailStub) recordedPaths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

func (s *systemLogDetailStub) recordedEscapedPaths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.escapedPaths...)
}

// runSystemGet runs `logs system get` with args against srv, through the
// `logs system` group so the registration is exercised too.
func runSystemGet(t *testing.T, srv *httptest.Server, apiKey string, jsonMode bool, args ...string) (string, string, error) {
	t.Helper()
	prevClient, prevOutput := cmd.APIClient, cmd.Output
	t.Cleanup(func() { cmd.APIClient, cmd.Output = prevClient, prevOutput })

	var out, errOut bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, apiKey, "", "", "", false)
	cmd.Output = output.NewWithWriter(&out, &errOut, jsonMode, false)

	c := newSystemCmd()
	c.SilenceUsage = true
	c.SilenceErrors = true
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs(append([]string{"get"}, args...))
	err := c.Execute()
	return out.String(), errOut.String(), err
}

// systemLogDetailWith returns the detail capture with changes applied,
// re-encoded.
func systemLogDetailWith(t *testing.T, changes map[string]interface{}) string {
	t.Helper()
	var m map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(liveSystemLogDetailJSON), &m))
	for k, v := range changes {
		m[k] = v
	}
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return string(b)
}

// systemLogDetailTable returns the header cells and the data rows of a
// rendered key/value table, without the renderer's colour codes, keyed by the
// label.
func systemLogDetailTable(t *testing.T, stdout string) ([]string, map[string]string) {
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

// requireLogNotFound asserts err is a 404-shaped API error (exit 3) and
// nothing reached stdout.
func requireLogNotFound(t *testing.T, stdout string, err error) *apierrors.APIError {
	t.Helper()
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitNotFound, apierrors.ExitCodeFor(err))
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
	assert.Equal(t, http.StatusNotFound, apiErr.StatusCode)
	assert.Empty(t, stdout)
	return apiErr
}

// TestSystemGet reads the captured detail through `logs system get` and
// checks the one request and the key/value rows.
func TestSystemGet(t *testing.T) {
	stub, srv := newSystemLogDetailStub(t, http.StatusOK, liveSystemLogDetailJSON)
	stdout, _, err := runSystemGet(t, srv, "test-key", false, liveSystemLogDetailID)
	require.NoError(t, err)
	assert.Equal(t, []string{"/v2/api/logs/system/internal/" + liveSystemLogDetailID}, stub.recordedPaths())

	header, rows := systemLogDetailTable(t, stdout)
	assert.Equal(t, []string{"Field", "Value"}, header)
	for label, want := range map[string]string{
		"ID":               liveSystemLogDetailID,
		"Operation":        "AI_COMPLETION_METRIC_PROCESSING",
		"Status":           "FAILURE",
		"Created":          "2026-09-18 06:49:09 UTC",
		"System":           "REVENIUM",
		"Team":             "<team>",
		"Details":          "Error processing AI completion metric, please contact Revenium support! (reference: cron_2a5fc45db571_20260918_004309-94674)",
		"Suggested Action": "An unexpected error occurred while processing this event. Contact Revenium support if this persists.",
		"Transaction ID":   "",
		"Trace ID":         "",
		"Reference":        "cron_2a5fc45db571_20260918_004309-94674",
	} {
		got, ok := rows[label]
		require.True(t, ok, "row %q missing from:\n%s", label, stdout)
		assert.Equal(t, want, got, "row %q", label)
	}
}

// TestSystemGetJSON: --json prints the one detail object as the server sent
// it.
func TestSystemGetJSON(t *testing.T) {
	_, srv := newSystemLogDetailStub(t, http.StatusOK, liveSystemLogDetailJSON)
	stdout, _, err := runSystemGet(t, srv, "test-key", true, liveSystemLogDetailID)
	require.NoError(t, err)
	var got, want map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
	require.NoError(t, json.Unmarshal([]byte(liveSystemLogDetailJSON), &want))
	assert.Equal(t, want, got)
}

// TestSystemGetEchoCheck: a 200 that is not an object carrying the argument
// as its id is not this entry, so it exits 3 with nothing printed.
func TestSystemGetEchoCheck(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"object without id", `{"operation":"X","status":"INFO"}`},
		{"object with another id", systemLogDetailWith(t, map[string]interface{}{"id": liveSystemLogDetailID + "x"})},
		{"array", `[{"id":"` + liveSystemLogDetailID + `"}]`},
	} {
		for _, jsonMode := range []bool{false, true} {
			name := tc.name + " table"
			if jsonMode {
				name = tc.name + " json"
			}
			t.Run(name, func(t *testing.T) {
				_, srv := newSystemLogDetailStub(t, http.StatusOK, tc.body)
				stdout, _, err := runSystemGet(t, srv, "test-key", jsonMode, liveSystemLogDetailID)
				requireLogNotFound(t, stdout, err)
			})
		}
	}
}

// TestSystemGetHelpOpensWithUndocumentedNotice: get's help opens with the
// notice and the command carries the undocumented annotation.
func TestSystemGetHelpOpensWithUndocumentedNotice(t *testing.T) {
	get, _, err := newSystemCmd().Find([]string{"get"})
	require.NoError(t, err)
	require.Equal(t, "get", get.Name())
	assert.True(t, strings.HasPrefix(get.Long, undocumentedNotice), "get help must open with the notice")
	assert.Equal(t, "true", get.Annotations["undocumented"])
	assert.Contains(t, get.Long, "exits 2")
}

// requireLogRefused asserts err is a validation refusal (exit 4) made before
// any request, with nothing on stdout.
func requireLogRefused(t *testing.T, stub *systemLogDetailStub, stdout string, err error) *apierrors.ValidationError {
	t.Helper()
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
	var valErr *apierrors.ValidationError
	require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
	assert.Empty(t, stub.recordedPaths(), "refused before any request")
	assert.Empty(t, stdout)
	return valErr
}

// TestSystemGetRefused: every argument get cannot send as one path segment is
// refused with exit 4 before a request is made.
func TestSystemGetRefused(t *testing.T) {
	controlArgs := map[string]bool{"a\x1bb": true, "a\u009bb": true, "a\xffb": true}
	shapeArgs := map[string]bool{
		"a/b": true, "a?b": true, "a&b": true, "a#b": true, "a%2Fb": true,
		"../x": true, "..\\x": true, ".": true, "..": true,
	}
	for _, arg := range []string{
		"", "   ", "a\x1bb", "a\u009bb", "a\xffb", "a/b", "a?b", "a&b", "a#b", "a%2Fb", "../x", "..\\x", ".", "..",
	} {
		t.Run(strconv.Quote(arg), func(t *testing.T) {
			stub, srv := newSystemLogDetailStub(t, http.StatusOK, liveSystemLogDetailJSON)
			stdout, _, err := runSystemGet(t, srv, "test-key", true, arg)
			valErr := requireLogRefused(t, stub, stdout, err)
			if controlArgs[arg] {
				assert.NotContains(t, valErr.Message, arg, "a control refusal does not echo the argument")
			}
			if shapeArgs[arg] {
				assert.Contains(t, valErr.Message, "ID column of revenium logs system list")
			}
		})
	}
}

// TestSystemGetPathEscape: an id with a space is sent escaped as one path
// segment, and an entry whose id holds a space prints.
func TestSystemGetPathEscape(t *testing.T) {
	stub, srv := newSystemLogDetailStub(t, http.StatusOK, systemLogDetailWith(t, map[string]interface{}{"id": "a b"}))
	stdout, _, err := runSystemGet(t, srv, "test-key", false, "a b")
	require.NoError(t, err)
	escaped := stub.recordedEscapedPaths()
	require.Len(t, escaped, 1)
	assert.True(t, strings.HasSuffix(escaped[0], "/internal/a%20b"), "escaped path: %s", escaped[0])
	_, rows := systemLogDetailTable(t, stdout)
	assert.Equal(t, "a b", rows["ID"])
}

// TestSystemGetControlCharsStripped: a server string cannot carry an escape
// sequence into the terminal, and --json keeps the value exactly.
func TestSystemGetControlCharsStripped(t *testing.T) {
	const details = "bad\x1b[31m (reference: r\x07-1)"
	const operation = "OP\x07"
	body := systemLogDetailWith(t, map[string]interface{}{"details": details, "operation": operation})

	_, srv := newSystemLogDetailStub(t, http.StatusOK, body)
	stdout, _, err := runSystemGet(t, srv, "test-key", false, liveSystemLogDetailID)
	require.NoError(t, err)
	_, rows := systemLogDetailTable(t, stdout)
	assert.Equal(t, "bad[31m (reference: r-1)", rows["Details"])
	assert.Equal(t, "OP", rows["Operation"])
	assert.Equal(t, "r-1", rows["Reference"])
	// The renderer writes its own colour codes, so ESC is not asserted absent
	// everywhere: only that none follows the server's text.
	assert.NotContains(t, stdout, "bad\x1b")
	assert.NotContains(t, stdout, "\x07")

	_, srv = newSystemLogDetailStub(t, http.StatusOK, body)
	stdout, _, err = runSystemGet(t, srv, "test-key", true, liveSystemLogDetailID)
	require.NoError(t, err)
	var got map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
	assert.Equal(t, details, got["details"], "--json keeps the server's value")
	assert.Equal(t, operation, got["operation"], "--json keeps the server's value")
}

// bothModes runs fn once in table mode and once under --json.
func bothModes(t *testing.T, fn func(t *testing.T, jsonMode bool)) {
	t.Helper()
	for _, jsonMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%v", jsonMode), func(t *testing.T) { fn(t, jsonMode) })
	}
}

// TestSystemGetDecodeMiss: the API's 400 for an id it cannot decode is its
// not-found for this route, so it exits 3 with the no-match message.
func TestSystemGetDecodeMiss(t *testing.T) {
	bothModes(t, func(t *testing.T, jsonMode bool) {
		_, srv := newSystemLogDetailStub(t, http.StatusBadRequest, liveErrorBody(t, "G02"))
		stdout, _, err := runSystemGet(t, srv, "test-key", jsonMode, "noSuchLog39")
		apiErr := requireLogNotFound(t, stdout, err)
		assert.Contains(t, apiErr.Message, "No System log entry matched")
	})
}

// TestSystemGetOther400: a 400 that is not the decode miss stays a bad
// request (exit 4).
func TestSystemGetOther400(t *testing.T) {
	for name, body := range map[string]string{
		"bare":       `{"error":"Bad Request","status":400}`,
		"status 400": liveErrorBody(t, "P19"),
	} {
		t.Run(name, func(t *testing.T) {
			_, srv := newSystemLogDetailStub(t, http.StatusBadRequest, body)
			stdout, _, err := runSystemGet(t, srv, "test-key", false, liveSystemLogDetailID)
			require.Error(t, err)
			assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
			var apiErr *apierrors.APIError
			require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
			assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
			assert.NotContains(t, err.Error(), "No System log entry matched")
			assert.Empty(t, stdout)
		})
	}
}

// requireLogForbidden asserts err is the wrapped 403 (exit 2) with the
// unreadable-entry hint, and nothing reached stdout.
func requireLogForbidden(t *testing.T, stdout string, err error) {
	t.Helper()
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitAuth, apierrors.ExitCodeFor(err))
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
	assert.Equal(t, http.StatusForbidden, apiErr.StatusCode)
	assert.Contains(t, err.Error(), "not readable with this API key")
	assert.Contains(t, err.Error(), "another team")
	assert.NotContains(t, err.Error(), "No System log entry matched")
	assert.Empty(t, stdout)
}

// TestSystemGetForbidden: a 403 is never reported as not found. It keeps
// exit 2 and the API error, with a hint that the entry may not exist or may
// belong to another team.
func TestSystemGetForbidden(t *testing.T) {
	bothModes(t, func(t *testing.T, jsonMode bool) {
		_, srv := newSystemLogDetailStub(t, http.StatusForbidden, liveErrorBody(t, "G07"))
		stdout, _, err := runSystemGet(t, srv, "test-key", jsonMode, "drq6MZx")
		requireLogForbidden(t, stdout, err)
	})
}

// TestSystemGetForbiddenMeteringKey: with a metering key the 403 keeps the
// client's metering-key hint as well as the log hint, and the key's value is
// printed nowhere.
func TestSystemGetForbiddenMeteringKey(t *testing.T) {
	key := "rev_mk_" + "TESTKEY123"
	bothModes(t, func(t *testing.T, jsonMode bool) {
		_, srv := newSystemLogDetailStub(t, http.StatusForbidden, liveErrorBody(t, "G07"))
		stdout, stderr, err := runSystemGet(t, srv, key, jsonMode, "drq6MZx")
		requireLogForbidden(t, stdout, err)
		assert.Contains(t, err.Error(), "Metering keys can send usage data but cannot read data back")
		for name, out := range map[string]string{"stdout": stdout, "stderr": stderr, "error": err.Error()} {
			assert.NotContains(t, out, key, name)
		}
	})
}

// TestSystemGetServerError: a 5xx is a failed request (exit 1), never a
// no-match.
func TestSystemGetServerError(t *testing.T) {
	_, srv := newSystemLogDetailStub(t, http.StatusInternalServerError,
		`{"status":500,"error":"Internal Server Error","message":"boom"}`)
	stdout, _, err := runSystemGet(t, srv, "test-key", false, liveSystemLogDetailID)
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitGeneral, apierrors.ExitCodeFor(err))
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
	assert.Equal(t, http.StatusInternalServerError, apiErr.StatusCode)
	assert.NotContains(t, err.Error(), "No System log entry matched")
	assert.Empty(t, stdout)
}

// TestSystemGetNotFound: a real 404 exits 3 with nothing on stdout.
func TestSystemGetNotFound(t *testing.T) {
	bothModes(t, func(t *testing.T, jsonMode bool) {
		_, srv := newSystemLogDetailStub(t, http.StatusNotFound, `{"status":404,"error":"Not Found","message":"Not Found"}`)
		stdout, _, err := runSystemGet(t, srv, "test-key", jsonMode, liveSystemLogDetailID)
		requireLogNotFound(t, stdout, err)
	})
}
