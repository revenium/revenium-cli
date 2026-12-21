package metrics

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompletionMetrics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/api/sources/metrics/ai/completions", r.URL.Path)
		assert.NotEmpty(t, r.URL.Query().Get("startDate"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"id": "txn-c-1", "transactionId": "txn-c-1", "model": "gpt-3.5-turbo", "inputTokenCount": 20000, "outputTokenCount": 5000, "cacheReadTokenCount": 1000, "reasoningTokenCount": 500, "timeToFirstToken": 250, "tokensPerMinute": 3000, "requestDuration": 5000, "stopReason": "END", "totalCost": 0.125, "organization": {"id": "org-1", "label": "Acme Corp"}, "agent": "chat-bot", "subscriberCredential": {"id": "cred-1", "label": "Alice"}, "squadId": "sq-c-1", "squadName": "Loan Processing", "squadRole": "planner"}]`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	fromFlag = "2024-01-01T00:00:00Z"
	toFlag = "2024-01-31T23:59:59Z"

	c := newCompletionsCmd()
	c.SetOut(&buf)
	err := c.Execute()

	require.NoError(t, err)
	out := buf.String()
	assert.Contains(t, out, "gpt-3.5-turbo")
	assert.Contains(t, out, "20,000")
	assert.Contains(t, out, "5,000")
	assert.Contains(t, out, "1,000")
	assert.Contains(t, out, "500")
	assert.Contains(t, out, "250ms")
	assert.Contains(t, out, "3,000")
	assert.Contains(t, out, "5.00s")
	assert.Contains(t, out, "END")
	assert.Contains(t, out, "$0.12")
	assert.Contains(t, out, "Acme Corp")
	assert.Contains(t, out, "chat-bot")
	assert.Contains(t, out, "Alice")
	assert.Contains(t, out, "Squad")
	// squadName present -> Squad column renders the name, not the id (D-06)
	assert.Contains(t, out, "Loan Processing")
}

func TestCompletionMetricsHeadersEndWithSquad(t *testing.T) {
	assert.Equal(t, "Squad", completionsTableDef.Headers[len(completionsTableDef.Headers)-1])
}

// TestCompletionMetricsSquadIDOnly proves that when a row is tagged with a
// squadId but no squadName, the Squad column falls back to the id (D-06).
func TestCompletionMetricsSquadIDOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"id": "txn-c-2", "transactionId": "txn-c-2", "model": "gpt-3.5-turbo", "squadId": "sq-c-2"}]`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	fromFlag = "2024-01-01T00:00:00Z"
	toFlag = "2024-01-31T23:59:59Z"

	c := newCompletionsCmd()
	c.SetOut(&buf)
	err := c.Execute()

	require.NoError(t, err)
	assert.Contains(t, buf.String(), "sq-c-2")
}

// TestCompletionMetricsUntaggedSquadBlank proves an untagged row renders a
// blank Squad cell (no em-dash placeholder, D-07).
func TestCompletionMetricsUntaggedSquadBlank(t *testing.T) {
	row := map[string]interface{}{"id": "txn-c-3", "transactionId": "txn-c-3", "model": "gpt-3.5-turbo"}
	assert.Equal(t, "", squadCell(row))
}

func TestCompletionMetricsEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	fromFlag = "2024-01-01T00:00:00Z"
	toFlag = "2024-01-31T23:59:59Z"

	c := newCompletionsCmd()
	c.SetOut(&buf)
	err := c.Execute()

	require.NoError(t, err)
	assert.Contains(t, buf.String(), "No metrics found.")
}

// runCompletionsGet runs `metrics completions get <args>` against srv and
// returns what the formatter wrote to stdout. Callers set the window with
// setWindow first.
func runCompletionsGet(t *testing.T, srv *httptest.Server, jsonMode bool, args ...string) (string, error) {
	t.Helper()
	stdout, _, err := runCompletionsList(t, srv, jsonMode, append([]string{"get"}, args...)...)
	return stdout, err
}

// TestCompletionsGetFallback proves a hashed id that is no transactionId still
// resolves: the list is asked first, finds nothing, and the hashed-id GET is
// made with the id PathEscaped and x-api-key auth.
func TestCompletionsGetFallback(t *testing.T) {
	setWindow(t, "", "")
	t.Run("hashed id through the stub", func(t *testing.T) {
		stub, srv := newCompletionsStub(t)

		table, err := runCompletionsGet(t, srv, false, "hD4ddd")
		require.NoError(t, err)
		assert.Contains(t, table, "txn-d-only")
		assert.Equal(t, url.Values{"transactionId": {"hD4ddd"}}, onlyRequest(t, stub),
			"get asks the list first, with the argument as the transactionId and no window")
		require.Len(t, stub.hashedRequests(), 1)
		assert.Equal(t, completionsHashedPath+"hD4ddd", stub.hashedRequests()[0].path)

		stdout, err := runCompletionsGet(t, srv, true, "hD4ddd")
		require.NoError(t, err)
		var obj map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(stdout), &obj), "stdout: %s", stdout)
		assert.Equal(t, "hD4ddd", obj["id"])
	})

	t.Run("escaped hashed path and platform auth", func(t *testing.T) {
		var hashed int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == completionsListPath {
				assert.Equal(t, "txn/abc", r.URL.Query().Get("transactionId"))
				fmt.Fprint(w, `{"page":{"size":100,"totalElements":0,"totalPages":0,"number":0}}`)
				return
			}
			hashed++
			// r.URL.Path is decoded (%2F -> /); EscapedPath() keeps the
			// wire form, proving url.PathEscape was applied.
			assert.Equal(t, "/v2/api/sources/metrics/ai/completions/txn%2Fabc", r.URL.EscapedPath())
			assert.Equal(t, "test-key", r.Header.Get("x-api-key"))
			assert.Empty(t, r.Header.Get("Authorization"))
			fmt.Fprint(w, `{"id": "l3Ka8j", "transactionId": "txn-test-002", "model": "gpt-4-turbo", "inputTokenCount": 75, "outputTokenCount": 125, "totalCost": 0.23, "stopReason": "END", "organization": {"id": "org-1", "label": "Acme Corp"}}`)
		}))
		t.Cleanup(srv.Close)

		out, err := runCompletionsGet(t, srv, false, "txn/abc")
		require.NoError(t, err)
		assert.Equal(t, 1, hashed)
		assert.Contains(t, out, "gpt-4-turbo")
		assert.Contains(t, out, "txn-test-002")
		assert.Contains(t, out, "Acme Corp")
	})
}

// TestCompletionsGetOneMatch proves a transactionId held by one record renders
// that record, as one JSON object, without touching the hashed-id endpoint.
func TestCompletionsGetOneMatch(t *testing.T) {
	setWindow(t, "", "")
	stub, srv := newCompletionsStub(t)

	table, err := runCompletionsGet(t, srv, false, "txn-d-only")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"transactionId": {"txn-d-only"}}, onlyRequest(t, stub),
		"get sends the transactionId alone: no startDate, no endDate")
	assert.Empty(t, stub.hashedRequests())
	assert.Contains(t, table, "txn-d-only")
	assert.Contains(t, table, "gpt-4o-mini")

	stdout, err := runCompletionsGet(t, srv, true, "txn-d-only")
	require.NoError(t, err)
	var obj map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &obj), "stdout: %s", stdout)
	assert.Equal(t, "hD4ddd", obj["id"])
	var arr []map[string]interface{}
	assert.Error(t, json.Unmarshal([]byte(stdout), &arr), "one match is one object, not an array")
	assert.Empty(t, stub.hashedRequests())
}

// TestCompletionsGetAmbiguous proves several records under one transactionId
// are refused with exit 4 and every candidate listed, never one picked.
func TestCompletionsGetAmbiguous(t *testing.T) {
	setWindow(t, "", "")
	for _, jsonMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%v", jsonMode), func(t *testing.T) {
			stub, srv := newCompletionsStub(t)

			stdout, err := runCompletionsGet(t, srv, jsonMode, sharedTxID)
			require.Error(t, err)
			assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
			var valErr *apierrors.ValidationError
			require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T", err)
			assert.Empty(t, stdout, "a refusal renders nothing")
			assert.Empty(t, stub.hashedRequests(), "an ambiguity never falls back to the hashed id")

			msg := err.Error()
			assert.Contains(t, msg, "3 completions share transactionId")
			for _, want := range []struct{ id, at string }{
				{"hA1aaa", "2026-11-01 10:00:03 UTC"},
				{"hB2bbb", "2026-11-01 10:00:02 UTC"},
				{"hC3ccc", "2026-11-01 10:00:01 UTC"},
			} {
				assert.True(t, hasLineWith(msg, want.id, want.at), "no line lists %s at %s:\n%s", want.id, want.at, msg)
			}
			assert.Contains(t, msg, "revenium metrics completions get <hashed-id>")
			assert.Contains(t, msg, "--transaction-id "+sharedTxID+" --json")
		})
	}
}

// TestCompletionsGetAmbiguousQuotesSuggestion proves the command the
// ambiguity refusal suggests carries the transactionId as one shell word.
func TestCompletionsGetAmbiguousQuotesSuggestion(t *testing.T) {
	setWindow(t, "", "")
	stub, srv := newCompletionsStub(t)
	setStub(stub, func(s *completionsStub) {
		for _, r := range []map[string]interface{}{
			completionRow("hS1sss", "txn 1", "trace-s", "2026-11-01T07:00:02Z", "gpt-4o", "OPENAI", 0.001, ""),
			completionRow("hS2sss", "txn 1", "trace-s", "2026-11-01T07:00:01Z", "gpt-4o", "OPENAI", 0.001, ""),
		} {
			s.rows = append(s.rows, r)
			s.byHashedID[r["id"].(string)] = r
		}
	})

	stdout, err := runCompletionsGet(t, srv, false, "txn 1")
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
	assert.Empty(t, stdout)
	msg := err.Error()
	assert.Contains(t, msg, "hS1sss")
	assert.Contains(t, msg, "hS2sss")
	assert.Contains(t, msg, `--transaction-id 'txn 1' --json`)
}

// hasLineWith reports whether one line of msg contains every part.
func hasLineWith(msg string, parts ...string) bool {
	for _, l := range strings.Split(msg, "\n") {
		all := true
		for _, p := range parts {
			if !strings.Contains(l, p) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

// requireRefusedBeforeRequest asserts err is a *ValidationError (exit 4) and
// that get sent nothing and rendered nothing.
func requireRefusedBeforeRequest(t *testing.T, stub *completionsStub, stdout string, err error) *apierrors.ValidationError {
	t.Helper()
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
	var valErr *apierrors.ValidationError
	require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
	assert.Empty(t, stub.listRequests(), "refused before any list request")
	assert.Empty(t, stub.hashedRequests(), "refused before any hashed-id request")
	assert.Empty(t, stdout)
	return valErr
}

// TestCompletionsGetUUIDRefused proves a UUID, the event id a metering send
// returns, is refused before any request and the --transaction-id route named.
func TestCompletionsGetUUIDRefused(t *testing.T) {
	setWindow(t, "", "")
	for _, id := range []string{
		"3f1c2a9e-b4b7-4c1a-8a2f-0123456789ab",
		"3F1C2A9E-B4B7-4C1A-8A2F-0123456789AB",
	} {
		t.Run(id, func(t *testing.T) {
			stub, srv := newCompletionsStub(t)
			stdout, err := runCompletionsGet(t, srv, true, id)
			valErr := requireRefusedBeforeRequest(t, stub, stdout, err)
			assert.Contains(t, valErr.Message, "--transaction-id "+id)
		})
	}
}

// TestCompletionsGetRefusesWindow proves --from or --to on get is refused
// rather than silently dropped or turned into a windowed count.
func TestCompletionsGetRefusesWindow(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"from", "2026-11-01T00:00:00Z", ""},
		{"to", "", "2026-11-02T00:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setWindow(t, tc.from, tc.to)
			stub, srv := newCompletionsStub(t)
			stdout, err := runCompletionsGet(t, srv, false, "txn-d-only")
			valErr := requireRefusedBeforeRequest(t, stub, stdout, err)
			assert.Contains(t, valErr.Message, "--transaction-id")
			assert.Contains(t, valErr.Message, "--from")
		})
	}
}

// TestCompletionsGetBlankRefused proves an empty or whitespace-only argument
// is refused before any request, with one message and one exit code (4)
// whichever blank form it takes.
func TestCompletionsGetBlankRefused(t *testing.T) {
	setWindow(t, "", "")
	for _, tc := range []struct{ name, arg string }{
		{"empty", ""},
		{"spaces", "   "},
		{"tab", "\t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub, srv := newCompletionsStub(t)
			stdout, err := runCompletionsGet(t, srv, false, tc.arg)
			valErr := requireRefusedBeforeRequest(t, stub, stdout, err)
			assert.Equal(t, "get needs a transactionId or a hashed id; the argument is blank", valErr.Message)
		})
	}
}

// TestCompletionsGetControlCharRefused proves an argument holding a control
// character (C0, DEL or C1) or bytes that are not valid UTF-8 is refused
// before any request, and that the refusal does not echo the argument.
func TestCompletionsGetControlCharRefused(t *testing.T) {
	setWindow(t, "", "")
	for _, tc := range []struct{ name, arg string }{
		{"ESC", "a\x1bb"},
		{"newline", "a\nb"},
		{"DEL", "a\x7fb"},
		{"C1 CSI", "a\u009bb"},
		{"invalid UTF-8", "a\xffb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub, srv := newCompletionsStub(t)
			stdout, err := runCompletionsGet(t, srv, false, tc.arg)
			valErr := requireRefusedBeforeRequest(t, stub, stdout, err)
			assert.Contains(t, valErr.Message, "control character")
			for _, bad := range []string{"\x1b", "\n", "\x7f", "\u009b"} {
				assert.NotContains(t, valErr.Message, bad, "the refusal must not echo a control character")
			}
			assert.False(t, strings.Contains(valErr.Message, "\xff"), "the refusal must not echo invalid UTF-8")
		})
	}
}

// TestCompletionsGetReservedCharacters proves a transactionId holding ?, &, #
// or % is looked up through the list filter like any other, and that an
// argument holding one of those characters or a traversal sequence, which
// cannot be a hashed id, is never sent to the hashed-id path.
func TestCompletionsGetReservedCharacters(t *testing.T) {
	setWindow(t, "", "")
	for _, tc := range []struct{ hashedID, txID string }{
		{"hO6ooo", "order#42"},
		{"hP7ppp", "run-50%"},
		{"hQ8qqq", "a&b=c?d"},
	} {
		t.Run("found "+tc.txID, func(t *testing.T) {
			stub, srv := newCompletionsStub(t)
			setStub(stub, func(s *completionsStub) {
				for _, r := range []map[string]interface{}{
					completionRow("hO6ooo", "order#42", "trace-o", "2026-11-01T08:00:03Z", "gpt-4o", "OPENAI", 0.001, ""),
					completionRow("hP7ppp", "run-50%", "trace-p", "2026-11-01T08:00:02Z", "gpt-4o", "OPENAI", 0.001, ""),
					completionRow("hQ8qqq", "a&b=c?d", "trace-q", "2026-11-01T08:00:01Z", "gpt-4o", "OPENAI", 0.001, ""),
				} {
					s.rows = append(s.rows, r)
					s.byHashedID[r["id"].(string)] = r
				}
			})

			stdout, err := runCompletionsGet(t, srv, true, tc.txID)
			require.NoError(t, err)
			var obj map[string]interface{}
			require.NoError(t, json.Unmarshal([]byte(stdout), &obj), "stdout: %s", stdout)
			assert.Equal(t, tc.hashedID, obj["id"])
			assert.Equal(t, url.Values{"transactionId": {tc.txID}}, onlyRequest(t, stub))
			assert.Empty(t, stub.hashedRequests())
		})
	}

	for _, id := range []string{"a?b", "x&y", "50%off", "../x", `..\x`, ".", "..", "reference-data", "export"} {
		t.Run("miss "+id, func(t *testing.T) {
			stub, srv := newCompletionsStub(t)

			stdout, err := runCompletionsGet(t, srv, true, id)
			require.Error(t, err)
			assert.Equal(t, apierrors.ExitNotFound, apierrors.ExitCodeFor(err))
			var apiErr *apierrors.APIError
			require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
			assert.Equal(t, http.StatusNotFound, apiErr.StatusCode)
			assert.Equal(t, fmt.Sprintf("No completion matched %q as a transactionId or a hashed id.", id), err.Error())
			assert.Len(t, stub.listRequests(), 1)
			assert.Empty(t, stub.hashedRequests(), "an argument that cannot be a hashed id never reaches the hashed-id path")
			assert.Empty(t, stdout)
		})
	}
}

// TestCompletionsGetReservedRoutes proves the API's own routes beside the
// hashed id (reference-data, export) and the dot segments are never sent to
// the hashed-id path, even when the server would answer them with 200 JSON:
// the list lookup runs, finds nothing, and get exits 3. A transactionId that
// is literally one of those values is still found by the list lookup.
func TestCompletionsGetReservedRoutes(t *testing.T) {
	setWindow(t, "", "")
	for _, value := range []string{"reference-data", "export", ".", ".."} {
		for _, jsonMode := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s json=%v", value, jsonMode), func(t *testing.T) {
				stub, srv := newCompletionsStub(t)
				setStub(stub, func(s *completionsStub) {
					s.byHashedID[value] = map[string]interface{}{"traceTypes": []interface{}{}, "stopReasons": []interface{}{}}
				})

				stdout, err := runCompletionsGet(t, srv, jsonMode, value)
				require.Error(t, err)
				assert.Equal(t, apierrors.ExitNotFound, apierrors.ExitCodeFor(err))
				assert.Equal(t, fmt.Sprintf("No completion matched %q as a transactionId or a hashed id.", value), err.Error())
				assert.Len(t, stub.listRequests(), 1)
				assert.Empty(t, stub.hashedRequests(), "a reserved route name never reaches the hashed-id path")
				assert.Empty(t, stdout)
			})
		}
	}

	t.Run("a transactionId named export is still found", func(t *testing.T) {
		stub, srv := newCompletionsStub(t)
		setStub(stub, func(s *completionsStub) {
			r := completionRow("hE1eee", "export", "trace-e", "2026-11-01T08:00:04Z", "gpt-4o", "OPENAI", 0.001, "")
			s.rows = append(s.rows, r)
			s.byHashedID["hE1eee"] = r
		})

		stdout, err := runCompletionsGet(t, srv, true, "export")
		require.NoError(t, err)
		var obj map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(stdout), &obj), "stdout: %s", stdout)
		assert.Equal(t, "hE1eee", obj["id"])
		assert.Len(t, stub.listRequests(), 1)
		assert.Empty(t, stub.hashedRequests())
	})
}

// TestCompletionsGetHashedAnswerWithoutID proves a hashed-id GET that answers
// 200 with an object carrying no id is not taken for a completion: get exits
// 3 with the no-match message and prints nothing. An ordinary hashed id still
// resolves.
func TestCompletionsGetHashedAnswerWithoutID(t *testing.T) {
	setWindow(t, "", "")
	for _, jsonMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("no id json=%v", jsonMode), func(t *testing.T) {
			stub, srv := newCompletionsStub(t)
			setStub(stub, func(s *completionsStub) {
				s.byHashedID["hZ9zzz"] = map[string]interface{}{"traceTypes": []interface{}{}, "stopReasons": []interface{}{}}
			})

			stdout, err := runCompletionsGet(t, srv, jsonMode, "hZ9zzz")
			require.Error(t, err)
			assert.Equal(t, apierrors.ExitNotFound, apierrors.ExitCodeFor(err))
			assert.Equal(t, `No completion matched "hZ9zzz" as a transactionId or a hashed id.`, err.Error())
			assert.Len(t, stub.listRequests(), 1)
			assert.Len(t, stub.hashedRequests(), 1)
			assert.Empty(t, stdout)
		})
	}

	t.Run("null id", func(t *testing.T) {
		stub, srv := newCompletionsStub(t)
		setStub(stub, func(s *completionsStub) {
			s.byHashedID["hY8yyy"] = map[string]interface{}{"id": nil, "model": "x"}
		})

		stdout, err := runCompletionsGet(t, srv, true, "hY8yyy")
		require.Error(t, err)
		assert.Equal(t, apierrors.ExitNotFound, apierrors.ExitCodeFor(err))
		assert.Equal(t, `No completion matched "hY8yyy" as a transactionId or a hashed id.`, err.Error())
		assert.Empty(t, stdout)
	})

	t.Run("ordinary hashed id still resolves", func(t *testing.T) {
		stub, srv := newCompletionsStub(t)

		stdout, err := runCompletionsGet(t, srv, true, "hD4ddd")
		require.NoError(t, err)
		var obj map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(stdout), &obj), "stdout: %s", stdout)
		assert.Equal(t, "hD4ddd", obj["id"])
		assert.Len(t, stub.listRequests(), 1)
		assert.Len(t, stub.hashedRequests(), 1)
	})

	t.Run("help names the reserved values", func(t *testing.T) {
		long := newCompletionsGetCmd().Long
		assert.Contains(t, long, "reference-data")
		assert.Contains(t, long, "export")
		assert.Contains(t, long, "exactly ., ..,")
	})
}

// setStub changes a stub's behaviour under its lock.
func setStub(stub *completionsStub, change func(s *completionsStub)) {
	stub.mu.Lock()
	defer stub.mu.Unlock()
	change(stub)
}

// TestCompletionsGetNoMatch proves an argument that is neither a
// transactionId nor a hashed id exits 3 with one message, whether the
// hashed-id GET answers 400 (what the API says for an undecodable id) or 404.
func TestCompletionsGetNoMatch(t *testing.T) {
	setWindow(t, "", "")
	for _, getStatus := range []int{0, http.StatusNotFound} {
		t.Run(fmt.Sprintf("hashed get status %d", getStatus), func(t *testing.T) {
			stub, srv := newCompletionsStub(t)
			setStub(stub, func(s *completionsStub) { s.getStatus = getStatus })

			stdout, err := runCompletionsGet(t, srv, true, "nope-123")
			require.Error(t, err)
			assert.Equal(t, apierrors.ExitNotFound, apierrors.ExitCodeFor(err))
			var apiErr *apierrors.APIError
			require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
			assert.Equal(t, http.StatusNotFound, apiErr.StatusCode)
			assert.Equal(t, `No completion matched "nope-123" as a transactionId or a hashed id.`, err.Error())
			assert.Len(t, stub.listRequests(), 1)
			assert.Len(t, stub.hashedRequests(), 1)
			assert.Empty(t, stdout)
		})
	}
}

// TestCompletionsGetServerError proves a failed request is never reported as
// no match: a list failure is returned unchanged without trying the hashed
// id, and a hashed-id failure other than 400/404 is returned unchanged.
func TestCompletionsGetServerError(t *testing.T) {
	setWindow(t, "", "")
	for _, tc := range []struct {
		name                  string
		listStatus, getStatus int
		wantExit              int
		wantHashed            int
	}{
		{"list 500", http.StatusInternalServerError, 0, apierrors.ExitGeneral, 0},
		{"list 403", http.StatusForbidden, 0, apierrors.ExitAuth, 0},
		{"hashed 500", 0, http.StatusInternalServerError, apierrors.ExitGeneral, 1},
		{"hashed 403", 0, http.StatusForbidden, apierrors.ExitAuth, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub, srv := newCompletionsStub(t)
			setStub(stub, func(s *completionsStub) { s.listStatus, s.getStatus = tc.listStatus, tc.getStatus })

			stdout, err := runCompletionsGet(t, srv, false, "nope-123")
			require.Error(t, err)
			assert.Equal(t, tc.wantExit, apierrors.ExitCodeFor(err))
			assert.NotContains(t, err.Error(), "No completion matched")
			assert.Len(t, stub.hashedRequests(), tc.wantHashed)
			assert.Empty(t, stdout)
		})
	}
}

// TestCompletionsGetAmbiguousAcrossPages proves matches split across pages
// are all counted before get decides, so the refusal lists every one.
func TestCompletionsGetAmbiguousAcrossPages(t *testing.T) {
	setWindow(t, "", "")
	stub, srv := newCompletionsStub(t)
	setStub(stub, func(s *completionsStub) { s.onePerPage = true })

	_, err := runCompletionsGet(t, srv, false, sharedTxID)
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
	assert.GreaterOrEqual(t, len(stub.listRequests()), 3, "every page is fetched")
	assert.Empty(t, stub.hashedRequests())
	msg := err.Error()
	assert.Contains(t, msg, "3 completions share transactionId")
	for _, id := range []string{"hA1aaa", "hB2bbb", "hC3ccc"} {
		assert.Contains(t, msg, id)
	}
}

// TestCompletionsGetUnrecognisedList proves a list response the client
// cannot read is an error, never zero matches.
func TestCompletionsGetUnrecognisedList(t *testing.T) {
	setWindow(t, "", "")
	stub, srv := newCompletionsStub(t)
	setStub(stub, func(s *completionsStub) { s.unrecognised = true })

	_, err := runCompletionsGet(t, srv, false, "hD4ddd")
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitGeneral, apierrors.ExitCodeFor(err))
	assert.Contains(t, err.Error(), "unrecognised list response")
	assert.Empty(t, stub.hashedRequests())
}

// TestCompletionsGetTransportError proves a connection failure is never
// reported as no match or as a refusal.
func TestCompletionsGetTransportError(t *testing.T) {
	setWindow(t, "", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
	}))
	srv.Close()

	_, err := runCompletionsGet(t, srv, false, "hD4ddd")
	require.Error(t, err)
	code := apierrors.ExitCodeFor(err)
	assert.Contains(t, []int{apierrors.ExitGeneral, apierrors.ExitNetwork}, code, "got exit %d: %v", code, err)
	assert.NotContains(t, err.Error(), "No completion matched")
}

// TestCompletionsGetRequiresID proves a bare `get` (no id) is rejected by
// ExactArgs(1) before any HTTP call is made.
func TestCompletionsGetRequiresID(t *testing.T) {
	var buf bytes.Buffer
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newCompletionsCmd()
	c.SetOut(&buf)
	c.SetErr(&buf)
	c.SetArgs([]string{"get"})
	err := c.Execute()

	require.Error(t, err)
}

// TestCompletionsPrompts proves `metrics completions prompts <id>` GETs the
// single-object PromptDataResource (not a list) and renders its fields.
func TestCompletionsPrompts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/api/sources/metrics/ai/completions/l3KWol/prompts", r.URL.Path)
		assert.Equal(t, "test-key", r.Header.Get("x-api-key"))
		assert.Empty(t, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"systemPrompt": "You are a helpful assistant.", "inputMessages": "[{\"role\": \"user\", \"content\": \"Hello\"}]", "outputResponse": "I'm doing well!", "promptsTruncated": false}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newCompletionsCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"prompts", "l3KWol"})
	err := c.Execute()

	require.NoError(t, err)
	out := buf.String()
	assert.Contains(t, out, "You are a helpful assistant.")
	assert.Contains(t, out, "I'm doing well!")
	assert.Contains(t, out, "false")
}

// TestCompletionsPromptsHelpNamesHashedID proves the prompts help shows the
// only id the endpoint takes, the hashed id, and says how to find it.
func TestCompletionsPromptsHelpNamesHashedID(t *testing.T) {
	c := newCompletionsPromptsCmd()
	assert.Contains(t, c.Example, "revenium metrics completions prompts l3KWol")
	assert.NotContains(t, c.Example, "txn-", "the example must not show a transactionId")
	assert.Contains(t, c.Short, "hashed id")
	assert.Contains(t, c.Long, "hashed id")
	assert.Contains(t, c.Long, `"id" key of --json output`)
	assert.Contains(t, c.Long, "revenium metrics completions get <transactionId> --json")
}

// TestCompletionsReferenceData proves `metrics completions reference-data`
// takes no args, hits the no-id platform path, and joins the two string-array
// fields for display.
func TestCompletionsReferenceData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/api/sources/metrics/ai/completions/reference-data", r.URL.Path)
		assert.Equal(t, "test-key", r.Header.Get("x-api-key"))
		assert.Empty(t, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"traceTypes": ["chat", "document_analysis"], "stopReasons": ["END", "TIMEOUT"]}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newCompletionsCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"reference-data"})
	err := c.Execute()

	require.NoError(t, err)
	out := buf.String()
	assert.Contains(t, out, "chat, document_analysis")
	assert.Contains(t, out, "END, TIMEOUT")
}

// TestCompletionsReferenceDataNoArgs proves reference-data rejects a
// stray positional arg.
func TestCompletionsReferenceDataNoArgs(t *testing.T) {
	var buf bytes.Buffer
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newCompletionsCmd()
	c.SetOut(&buf)
	c.SetErr(&buf)
	c.SetArgs([]string{"reference-data", "unexpected"})
	err := c.Execute()

	require.Error(t, err)
}

func TestCompletionMetricsJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"id": "txn-c-1", "transactionId": "txn-c-1", "model": "gpt-3.5-turbo", "totalTokenCount": 25000, "totalCost": 0.125}]`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, true, false)

	fromFlag = "2024-01-01T00:00:00Z"
	toFlag = "2024-01-31T23:59:59Z"

	c := newCompletionsCmd()
	c.SetOut(&buf)
	err := c.Execute()

	require.NoError(t, err)
	var result []map[string]interface{}
	err = json.Unmarshal(buf.Bytes(), &result)
	require.NoError(t, err)
	assert.Len(t, result, 1)
	assert.Equal(t, "txn-c-1", result[0]["id"])
}

// TestCompletionsGetUnfilteredHost proves get counts only the rows that carry
// its exact transactionId, so a host that ignores or loosens the filter
// cannot make an unrelated record print as the match or appear in a refusal.
// Every record stays reachable by its own transactionId or by its hashed id,
// and none is reachable under another record's transactionId.
func TestCompletionsGetUnfilteredHost(t *testing.T) {
	setWindow(t, "", "")

	loneD := func(s *completionsStub) {
		s.idFilter = idFilterIgnored
		s.rows = []map[string]interface{}{s.byHashedID["hD4ddd"]}
	}
	ignored := func(s *completionsStub) { s.idFilter = idFilterIgnored }

	t.Run("lone unrelated row is not the match", func(t *testing.T) {
		stub, srv := newCompletionsStub(t)
		setStub(stub, loneD)

		stdout, err := runCompletionsGet(t, srv, true, "nope-123")
		require.Error(t, err)
		assert.Equal(t, apierrors.ExitNotFound, apierrors.ExitCodeFor(err))
		var apiErr *apierrors.APIError
		require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
		assert.Equal(t, http.StatusNotFound, apiErr.StatusCode)
		assert.Equal(t, `No completion matched "nope-123" as a transactionId or a hashed id.`, err.Error())
		assert.Empty(t, stdout)
		assert.Len(t, stub.listRequests(), 1)
		assert.Len(t, stub.hashedRequests(), 1)

		table, err := runCompletionsGet(t, srv, false, "nope-123")
		require.Error(t, err)
		assert.NotContains(t, table, "txn-d-only")
	})

	t.Run("lone unrelated row, hashed id resolves through the fallback", func(t *testing.T) {
		stub, srv := newCompletionsStub(t)
		setStub(stub, loneD)

		stdout, err := runCompletionsGet(t, srv, true, "hB2bbb")
		require.NoError(t, err)
		var obj map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(stdout), &obj), "stdout: %s", stdout)
		assert.Equal(t, "hB2bbb", obj["id"])
		require.Len(t, stub.hashedRequests(), 1)
		assert.Equal(t, completionsHashedPath+"hB2bbb", stub.hashedRequests()[0].path)
	})

	t.Run("unrelated rows are never an ambiguity", func(t *testing.T) {
		stub, srv := newCompletionsStub(t)
		setStub(stub, ignored)

		_, err := runCompletionsGet(t, srv, false, "nope-123")
		require.Error(t, err)
		assert.Equal(t, apierrors.ExitNotFound, apierrors.ExitCodeFor(err))
		var valErr *apierrors.ValidationError
		assert.False(t, errors.As(err, &valErr), "unrelated rows must not be refused as an ambiguity: %v", err)
		assert.NotContains(t, err.Error(), "share transactionId")
	})

	t.Run("one real match among unrelated rows", func(t *testing.T) {
		stub, srv := newCompletionsStub(t)
		setStub(stub, ignored)

		stdout, err := runCompletionsGet(t, srv, true, "txn-d-only")
		require.NoError(t, err)
		var obj map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(stdout), &obj), "stdout: %s", stdout)
		assert.Equal(t, "hD4ddd", obj["id"])
		var arr []map[string]interface{}
		assert.Error(t, json.Unmarshal([]byte(stdout), &arr), "one match is one object, not an array")
		assert.Empty(t, stub.hashedRequests())
		assert.Equal(t, url.Values{"transactionId": {"txn-d-only"}}, onlyRequest(t, stub))
	})

	t.Run("shared id lists only its own records", func(t *testing.T) {
		stub, srv := newCompletionsStub(t)
		setStub(stub, ignored)

		_, err := runCompletionsGet(t, srv, false, sharedTxID)
		require.Error(t, err)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
		msg := err.Error()
		assert.Contains(t, msg, "3 completions share transactionId")
		for _, id := range []string{"hA1aaa", "hB2bbb", "hC3ccc"} {
			assert.Contains(t, msg, id)
		}
		assert.NotContains(t, msg, "hD4ddd")
		assert.NotContains(t, msg, "hU5uuu")
		assert.Empty(t, stub.hashedRequests())
	})

	t.Run("loose host", func(t *testing.T) {
		for _, arg := range []string{strings.ToUpper(sharedTxID), "TXN-D-ONLY", "txn-d"} {
			t.Run(arg, func(t *testing.T) {
				stub, srv := newCompletionsStub(t)
				setStub(stub, func(s *completionsStub) { s.idFilter = idFilterLoose })

				stdout, err := runCompletionsGet(t, srv, true, arg)
				require.Error(t, err)
				assert.Equal(t, apierrors.ExitNotFound, apierrors.ExitCodeFor(err), "never 0 or 4: %v", err)
				var apiErr *apierrors.APIError
				require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
				assert.Equal(t, http.StatusNotFound, apiErr.StatusCode)
				assert.Empty(t, stdout)
			})
		}
	})
}
