package metrics

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// sharedTxID is the transactionId that rows a, b and c share: three
// completions sent under one id, as a caller retrying or fanning out does.
const sharedTxID = "gen-dec-1793577161-X9nPLpQsc0bv5lPy09bX"

const (
	completionsListPath   = "/v2/api/sources/metrics/ai/completions"
	completionsHashedPath = "/v2/api/sources/metrics/ai/completions/"
)

// stubRequest is one request the completions stub received. path is decoded.
type stubRequest struct {
	method, path, rawQuery string
}

// idFilterMode is how the completions stub applies the transactionId and
// traceId keys of a list request. The zero value matches exactly, as a host
// that applies the filter does; the others stand in for a host that does not.
type idFilterMode int

const (
	// idFilterExact keeps a row only when its value equals the one sent.
	idFilterExact idFilterMode = iota
	// idFilterIgnored ignores both keys, so every row is returned.
	idFilterIgnored
	// idFilterLoose keeps a row when its value contains the one sent,
	// ignoring case.
	idFilterLoose
)

// completionsStub is an adversarial stand-in for the completions endpoints.
// It filters only on the exact keys transactionId and traceId, ignores every
// other key (so a misspelt key or transactionIds returns every row), and drops
// rows outside startDate/endDate whenever those are sent, so a default window
// the user did not ask for hides rows a, b and c.
type completionsStub struct {
	mu sync.Mutex
	t  *testing.T

	// rows are held in server order (requestTime descending).
	rows       []map[string]interface{}
	byHashedID map[string]map[string]interface{}

	// listStatus and getStatus force an error status on the list and
	// hashed-id endpoints; 0 answers normally.
	listStatus int
	getStatus  int
	// onePerPage answers one row per page, whatever size was asked for.
	onePerPage bool
	// unrecognised answers the list with an envelope the client cannot read.
	unrecognised bool
	// idFilter is how transactionId and traceId are applied; the zero value
	// is an exact match.
	idFilter idFilterMode

	requests []stubRequest
}

func completionRow(id, txID, traceID, requestTime, model, provider string, cost float64, squadID string) map[string]interface{} {
	return map[string]interface{}{
		"id":            id,
		"transactionId": txID,
		"traceId":       traceID,
		"requestTime":   requestTime,
		"model":         model,
		"provider":      provider,
		"totalCost":     cost,
		"squadId":       squadID,
	}
}

// newCompletionsStub starts the stub with rows d, a, b, c and u, in that
// (server) order, and closes it when the test ends.
func newCompletionsStub(t *testing.T) (*completionsStub, *httptest.Server) {
	t.Helper()
	recent := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	s := &completionsStub{
		t: t,
		rows: []map[string]interface{}{
			completionRow("hD4ddd", "txn-d-only", "trace-d", recent, "gpt-4o-mini", "OPENAI", 0.0009, "sq-9"),
			completionRow("hA1aaa", sharedTxID, "trace-abc", "2026-11-01T10:00:03Z", "openai/gpt-4o-mini", "OPENROUTER", 0.0031, "sq-1"),
			completionRow("hB2bbb", sharedTxID, "trace-abc", "2026-11-01T10:00:02Z", "anthropic/claude-3-haiku", "OPENROUTER", 0.0042, "sq-2"),
			completionRow("hC3ccc", sharedTxID, "trace-abc", "2026-11-01T10:00:01Z", "openai/gpt-4o", "openrouter", 0.0123, "sq-1"),
			completionRow("hU5uuu", "3f1c2a9e-b4b7-4c1a-8a2f-0123456789ab", "trace-u", "2026-11-01T09:00:00Z", "gpt-4o", "OPENAI", 0.002, "sq-9"),
		},
		byHashedID: map[string]map[string]interface{}{},
	}
	for _, r := range s.rows {
		s.byHashedID[r["id"].(string)] = r
	}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	return s, srv
}

func (s *completionsStub) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, stubRequest{method: r.Method, path: r.URL.Path, rawQuery: r.URL.RawQuery})
	w.Header().Set("Content-Type", "application/json")

	switch {
	case r.URL.Path == completionsListPath:
		s.serveList(w, r.URL.Query())
	case strings.HasPrefix(r.URL.Path, completionsHashedPath):
		if s.getStatus != 0 {
			w.WriteHeader(s.getStatus)
			fmt.Fprint(w, `{"message":"stub failure"}`)
			return
		}
		row, ok := s.byHashedID[strings.TrimPrefix(r.URL.Path, completionsHashedPath)]
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"message":"Failed to decode hashed Id"}`)
			return
		}
		writeJSON(s.t, w, row)
	default:
		s.t.Errorf("completions stub: unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"not found"}`)
	}
}

func (s *completionsStub) serveList(w http.ResponseWriter, q url.Values) {
	if s.listStatus != 0 {
		w.WriteHeader(s.listStatus)
		fmt.Fprint(w, `{"message":"stub failure"}`)
		return
	}
	if s.unrecognised {
		fmt.Fprint(w, `{"content":[]}`)
		return
	}

	start, hasStart := s.parseDate(q, "startDate")
	end, hasEnd := s.parseDate(q, "endDate")
	matched := make([]map[string]interface{}, 0, len(s.rows))
	for _, row := range s.rows {
		if q.Has("transactionId") && !s.idMatches(row["transactionId"], q.Get("transactionId")) {
			continue
		}
		if q.Has("traceId") && !s.idMatches(row["traceId"], q.Get("traceId")) {
			continue
		}
		if hasStart || hasEnd {
			at, err := time.Parse(time.RFC3339, row["requestTime"].(string))
			if err != nil {
				s.t.Errorf("completions stub: fixture requestTime %v: %v", row["requestTime"], err)
				continue
			}
			if hasStart && at.Before(start) {
				continue
			}
			if hasEnd && at.After(end) {
				continue
			}
		}
		matched = append(matched, row)
	}

	page := s.intParam(q, "page", 0)
	size := s.intParam(q, "size", 10)
	if s.onePerPage {
		size = 1
	}
	if len(matched) == 0 {
		writeJSON(s.t, w, map[string]interface{}{
			"page": map[string]interface{}{"size": size, "totalElements": 0, "totalPages": 0, "number": 0},
		})
		return
	}
	totalPages := (len(matched) + size - 1) / size
	lo := page * size
	if lo > len(matched) {
		lo = len(matched)
	}
	hi := lo + size
	if hi > len(matched) {
		hi = len(matched)
	}
	writeJSON(s.t, w, map[string]interface{}{
		"_embedded": map[string]interface{}{"aICompletionMetricResourceList": matched[lo:hi]},
		"page":      map[string]interface{}{"size": size, "totalElements": len(matched), "totalPages": totalPages, "number": page},
	})
}

// idMatches reports whether a row's id value passes the requested id under
// the stub's idFilter. Callers hold s.mu.
func (s *completionsStub) idMatches(have interface{}, want string) bool {
	switch s.idFilter {
	case idFilterIgnored:
		return true
	case idFilterLoose:
		return strings.Contains(strings.ToLower(fmt.Sprint(have)), strings.ToLower(want))
	default:
		return have == want
	}
}

func (s *completionsStub) parseDate(q url.Values, key string) (time.Time, bool) {
	if !q.Has(key) {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, q.Get(key))
	if err != nil {
		s.t.Errorf("completions stub: %s %q is not RFC 3339: %v", key, q.Get(key), err)
		return time.Time{}, false
	}
	return at, true
}

func (s *completionsStub) intParam(q url.Values, key string, def int) int {
	if !q.Has(key) {
		return def
	}
	n, err := strconv.Atoi(q.Get(key))
	if err != nil || n < 0 || (key == "size" && n == 0) {
		s.t.Errorf("completions stub: bad %s %q", key, q.Get(key))
		return def
	}
	return n
}

func writeJSON(t *testing.T, w http.ResponseWriter, v interface{}) {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("completions stub: encode response: %v", err)
	}
}

func (s *completionsStub) requestsTo(match func(path string) bool) []stubRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]stubRequest, 0, len(s.requests))
	for _, r := range s.requests {
		if match(r.path) {
			out = append(out, r)
		}
	}
	return out
}

// listRequests returns a copy of the requests made to the list endpoint.
func (s *completionsStub) listRequests() []stubRequest {
	return s.requestsTo(func(p string) bool { return p == completionsListPath })
}

// hashedRequests returns a copy of the requests made to the hashed-id endpoint.
func (s *completionsStub) hashedRequests() []stubRequest {
	return s.requestsTo(func(p string) bool { return strings.HasPrefix(p, completionsHashedPath) })
}

// filteredQuery returns u's query without the keys the client adds to every
// request (teamId, tenantId, page and size), leaving what the command chose.
func filteredQuery(u *url.URL) url.Values {
	q := u.Query()
	for _, k := range []string{"teamId", "tenantId", "page", "size"} {
		q.Del(k)
	}
	return q
}

// parsed returns a recorded request as a URL, for filteredQuery.
func (r stubRequest) parsed(t *testing.T) *url.URL {
	t.Helper()
	u, err := url.Parse(r.path + "?" + r.rawQuery)
	require.NoError(t, err)
	return u
}

// setWindow sets the package --from/--to variables for one test and clears
// them when it ends, so no test inherits another's window.
func setWindow(t *testing.T, from, to string) {
	t.Helper()
	fromFlag, toFlag = from, to
	t.Cleanup(func() { fromFlag, toFlag = "", "" })
}

// runCompletionsList runs `metrics completions` with args against srv and
// returns what the command wrote to stdout and stderr.
func runCompletionsList(t *testing.T, srv *httptest.Server, jsonMode bool, args ...string) (string, string, error) {
	t.Helper()
	prevClient, prevOutput := cmd.APIClient, cmd.Output
	t.Cleanup(func() { cmd.APIClient, cmd.Output = prevClient, prevOutput })

	var out, errOut bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&out, &errOut, jsonMode, false)

	c := newCompletionsCmd()
	c.SilenceUsage = true
	c.SilenceErrors = true
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs(args)
	err := c.Execute()
	return out.String(), errOut.String(), err
}

// jsonIDs decodes a JSON array of completions and returns each row's id.
func jsonIDs(t *testing.T, stdout string) []string {
	t.Helper()
	var rows []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &rows), "stdout: %s", stdout)
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = str(r, "id")
	}
	return ids
}

func TestCompletionsTransactionID(t *testing.T) {
	setWindow(t, "", "")
	stub, srv := newCompletionsStub(t)

	stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", sharedTxID)
	require.NoError(t, err)

	reqs := stub.listRequests()
	require.Len(t, reqs, 1)
	assert.Equal(t, url.Values{"transactionId": {sharedTxID}}, filteredQuery(reqs[0].parsed(t)),
		"an id lookup with no --from/--to must send the id alone: no startDate, no endDate, no transactionIds")
	assert.Equal(t, []string{"hA1aaa", "hB2bbb", "hC3ccc"}, jsonIDs(t, stdout))

	table, _, err := runCompletionsList(t, srv, false, "--transaction-id", sharedTxID)
	require.NoError(t, err)
	assert.Equal(t, 3, strings.Count(table, sharedTxID), "table:\n%s", table)
}

// onlyRequest asserts the stub saw exactly one list request and returns the
// keys the command chose for it.
func onlyRequest(t *testing.T, stub *completionsStub) url.Values {
	t.Helper()
	reqs := stub.listRequests()
	require.Len(t, reqs, 1)
	return filteredQuery(reqs[0].parsed(t))
}

func TestCompletionsTraceID(t *testing.T) {
	setWindow(t, "", "")
	stub, srv := newCompletionsStub(t)

	stdout, _, err := runCompletionsList(t, srv, true, "--trace-id", "trace-d")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"traceId": {"trace-d"}}, onlyRequest(t, stub))
	assert.Equal(t, []string{"hD4ddd"}, jsonIDs(t, stdout))
}

func TestCompletionsBothIDs(t *testing.T) {
	setWindow(t, "", "")

	t.Run("both match", func(t *testing.T) {
		stub, srv := newCompletionsStub(t)
		stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", sharedTxID, "--trace-id", "trace-abc")
		require.NoError(t, err)
		assert.Equal(t, url.Values{"transactionId": {sharedTxID}, "traceId": {"trace-abc"}}, onlyRequest(t, stub))
		assert.Equal(t, []string{"hA1aaa", "hB2bbb", "hC3ccc"}, jsonIDs(t, stdout))
	})

	t.Run("disjoint ids match nothing", func(t *testing.T) {
		stub, srv := newCompletionsStub(t)
		stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", sharedTxID, "--trace-id", "trace-d")
		require.NoError(t, err)
		assert.Equal(t, url.Values{"transactionId": {sharedTxID}, "traceId": {"trace-d"}}, onlyRequest(t, stub))
		assert.Equal(t, "[]", strings.TrimSpace(stdout))
	})
}

func TestCompletionsIDWithFrom(t *testing.T) {
	setWindow(t, "2026-11-01T10:00:02Z", "")
	stub, srv := newCompletionsStub(t)

	stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", sharedTxID)
	require.NoError(t, err)
	assert.Equal(t, url.Values{
		"transactionId": {sharedTxID},
		"startDate":     {"2026-11-01T10:00:02Z"},
	}, onlyRequest(t, stub), "an explicit --from is still sent, and no endDate is invented")
	assert.Equal(t, []string{"hA1aaa", "hB2bbb"}, jsonIDs(t, stdout))
}

func TestCompletionsIDWithFromAndTo(t *testing.T) {
	setWindow(t, "2026-11-01T10:00:01Z", "2026-11-01T10:00:02Z")
	stub, srv := newCompletionsStub(t)

	stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", sharedTxID)
	require.NoError(t, err)
	assert.Equal(t, url.Values{
		"transactionId": {sharedTxID},
		"startDate":     {"2026-11-01T10:00:01Z"},
		"endDate":       {"2026-11-01T10:00:02Z"},
	}, onlyRequest(t, stub))
	assert.Equal(t, []string{"hB2bbb", "hC3ccc"}, jsonIDs(t, stdout))
}

func TestCompletionsIDWithSquadID(t *testing.T) {
	setWindow(t, "", "")
	stub, srv := newCompletionsStub(t)
	stub.mu.Lock()
	stub.onePerPage = true
	stub.mu.Unlock()

	stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", sharedTxID, "--squad-id", "sq-1")
	require.NoError(t, err)

	reqs := stub.listRequests()
	require.Len(t, reqs, 3, "every page of the server-filtered result is fetched before the squad filter runs")
	for _, r := range reqs {
		assert.Equal(t, url.Values{"transactionId": {sharedTxID}}, filteredQuery(r.parsed(t)))
	}
	assert.Equal(t, []string{"hA1aaa", "hC3ccc"}, jsonIDs(t, stdout))
}

func TestCompletionsIDBlankRefused(t *testing.T) {
	setWindow(t, "", "")
	for _, tc := range []struct{ flag, value string }{
		{"transaction-id", ""},
		{"trace-id", "  "},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			stub, srv := newCompletionsStub(t)
			stdout, _, err := runCompletionsList(t, srv, true, "--"+tc.flag, tc.value)
			require.Error(t, err)
			assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
			var valErr *apierrors.ValidationError
			require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T", err)
			assert.Contains(t, valErr.Message, "--"+tc.flag)
			assert.Empty(t, stub.listRequests(), "a blank id must be refused before any request")
			assert.Empty(t, stub.hashedRequests())
			assert.Empty(t, stdout)
		})
	}
}

func TestCompletionsIDNoMatch(t *testing.T) {
	setWindow(t, "", "")
	_, srv := newCompletionsStub(t)

	table, _, err := runCompletionsList(t, srv, false, "--transaction-id", "nope")
	require.NoError(t, err)
	assert.Equal(t, "No metrics found.", strings.TrimSpace(table))

	stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", "nope")
	require.NoError(t, err)
	assert.Equal(t, "[]", strings.TrimSpace(stdout))

	table, _, err = runCompletionsList(t, srv, false, "--transaction-id", "txn-d-only")
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(table, "txn-d-only"), "table:\n%s", table)

	stdout, _, err = runCompletionsList(t, srv, true, "--transaction-id", "txn-d-only")
	require.NoError(t, err)
	assert.Equal(t, []string{"hD4ddd"}, jsonIDs(t, stdout))
}

func TestCompletionsIDKeepsServerOrder(t *testing.T) {
	setWindow(t, "", "")
	stub, srv := newCompletionsStub(t)
	stub.mu.Lock()
	stub.rows = []map[string]interface{}{stub.byHashedID["hC3ccc"], stub.byHashedID["hA1aaa"], stub.byHashedID["hB2bbb"]}
	stub.mu.Unlock()

	stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", sharedTxID)
	require.NoError(t, err)
	assert.Equal(t, []string{"hC3ccc", "hA1aaa", "hB2bbb"}, jsonIDs(t, stdout),
		"rows render in the order the server returned them, unsorted and not merged")
}

func TestCompletionsIDQueryEncoding(t *testing.T) {
	setWindow(t, "", "")
	stub, srv := newCompletionsStub(t)
	const id = "a&b=c#d +e"

	_, _, err := runCompletionsList(t, srv, true, "--transaction-id", id)
	require.NoError(t, err)
	q := onlyRequest(t, stub)
	assert.Equal(t, url.Values{"transactionId": {id}}, q, "the id must arrive as one value, byte for byte")
	assert.Equal(t, id, q.Get("transactionId"))
}

func TestCompletionsUUIDTransactionID(t *testing.T) {
	setWindow(t, "", "")
	stub, srv := newCompletionsStub(t)

	stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", "3f1c2a9e-b4b7-4c1a-8a2f-0123456789ab")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"transactionId": {"3f1c2a9e-b4b7-4c1a-8a2f-0123456789ab"}}, onlyRequest(t, stub))
	assert.Equal(t, []string{"hU5uuu"}, jsonIDs(t, stdout))
}

// TestCompletionsIDUnfilteredHost proves the list form shows only rows that
// carry the exact id it was given, even when the host ignores or loosens the
// id filter, and that a list run without an id flag is not filtered at all.
func TestCompletionsIDUnfilteredHost(t *testing.T) {
	ignored := func(s *completionsStub) { s.idFilter = idFilterIgnored }

	t.Run("transaction id", func(t *testing.T) {
		setWindow(t, "", "")
		stub, srv := newCompletionsStub(t)
		setStub(stub, ignored)
		stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", "txn-d-only")
		require.NoError(t, err)
		assert.Equal(t, []string{"hD4ddd"}, jsonIDs(t, stdout))
		assert.Equal(t, url.Values{"transactionId": {"txn-d-only"}}, onlyRequest(t, stub))
	})

	t.Run("shared transaction id", func(t *testing.T) {
		setWindow(t, "", "")
		stub, srv := newCompletionsStub(t)
		setStub(stub, ignored)
		stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", sharedTxID)
		require.NoError(t, err)
		assert.Equal(t, []string{"hA1aaa", "hB2bbb", "hC3ccc"}, jsonIDs(t, stdout))
	})

	t.Run("trace id", func(t *testing.T) {
		setWindow(t, "", "")
		stub, srv := newCompletionsStub(t)
		setStub(stub, ignored)
		stdout, _, err := runCompletionsList(t, srv, true, "--trace-id", "trace-d")
		require.NoError(t, err)
		assert.Equal(t, []string{"hD4ddd"}, jsonIDs(t, stdout))
		assert.Equal(t, url.Values{"traceId": {"trace-d"}}, onlyRequest(t, stub))
	})

	t.Run("nothing carries the id", func(t *testing.T) {
		setWindow(t, "", "")
		stub, srv := newCompletionsStub(t)
		setStub(stub, ignored)
		stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", "nope")
		require.NoError(t, err)
		assert.Equal(t, "[]", strings.TrimSpace(stdout))

		table, _, err := runCompletionsList(t, srv, false, "--transaction-id", "nope")
		require.NoError(t, err)
		assert.Equal(t, "No metrics found.", strings.TrimSpace(table))
	})

	t.Run("both ids, disjoint", func(t *testing.T) {
		setWindow(t, "", "")
		stub, srv := newCompletionsStub(t)
		setStub(stub, ignored)
		stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", sharedTxID, "--trace-id", "trace-d")
		require.NoError(t, err)
		assert.Equal(t, "[]", strings.TrimSpace(stdout))
	})

	t.Run("with squad", func(t *testing.T) {
		setWindow(t, "", "")
		stub, srv := newCompletionsStub(t)
		setStub(stub, ignored)
		stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", sharedTxID, "--squad-id", "sq-1")
		require.NoError(t, err)
		assert.Equal(t, []string{"hA1aaa", "hC3ccc"}, jsonIDs(t, stdout))
	})

	t.Run("loose host", func(t *testing.T) {
		setWindow(t, "", "")
		stub, srv := newCompletionsStub(t)
		setStub(stub, func(s *completionsStub) { s.idFilter = idFilterLoose })
		stdout, _, err := runCompletionsList(t, srv, true, "--transaction-id", "TXN-D")
		require.NoError(t, err)
		assert.Equal(t, "[]", strings.TrimSpace(stdout))

		stdout, _, err = runCompletionsList(t, srv, true, "--trace-id", "TRACE-ABC")
		require.NoError(t, err)
		assert.Equal(t, "[]", strings.TrimSpace(stdout))
	})

	t.Run("no id flag, no guard", func(t *testing.T) {
		setWindow(t, "2026-01-01T00:00:00Z", "")
		stub, srv := newCompletionsStub(t)
		setStub(stub, ignored)
		stdout, _, err := runCompletionsList(t, srv, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"hD4ddd", "hA1aaa", "hB2bbb", "hC3ccc", "hU5uuu"}, jsonIDs(t, stdout))
	})
}
