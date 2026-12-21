package metrics

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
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

// traceTestNow is the clock every traces test runs at.
var traceTestNow = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)

// liveTraceRowsJSON holds three verbatim rows from a traces list response on
// the dev platform, in server order. Only the team id in `_links` is redacted.
const liveTraceRowsJSON = `[
  {
    "_links": {
      "self": {
        "href": "/profitstream/v2/api/sources/metrics/ai/traces?teamId=<team>&period=TWELVE_MONTHS"
      }
    },
    "id": "20261002_021228_a0bfe9",
    "resourceType": "ai.trace.metric",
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
    "status": "SUCCESS",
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
    "environment": "cli"
  },
  {
    "_links": {
      "self": {
        "href": "/profitstream/v2/api/sources/metrics/ai/traces?teamId=<team>&period=TWELVE_MONTHS"
      }
    },
    "id": "00dddc56-c05a-4b10-840f-e59c2b3b74e9",
    "resourceType": "ai.trace.metric",
    "label": "00dddc56-c05a-4b10-840f-e59c2b3b74e9",
    "created": null,
    "updated": null,
    "traceTypes": [],
    "operationTypes": [
      "CHAT"
    ],
    "traceName": null,
    "agent": null,
    "squadId": null,
    "startTime": "2026-08-27T10:00:00Z",
    "endTime": "2026-08-27T10:00:05Z",
    "traceDuration": 5000,
    "status": "SUCCESS",
    "transactionCount": 1,
    "errorCount": 0,
    "models": [
      "gpt-4o"
    ],
    "providers": [
      "openai"
    ],
    "inputTokens": 1200,
    "outputTokens": 300,
    "totalTokens": 1500,
    "totalCost": 0.006,
    "environment": null
  },
  {
    "_links": {
      "self": {
        "href": "/profitstream/v2/api/sources/metrics/ai/traces?teamId=<team>&period=TWELVE_MONTHS"
      }
    },
    "id": "666d4e3e-16ee-4c4f-957e-6e950a7cdf98",
    "resourceType": "ai.trace.metric",
    "label": "666d4e3e-16ee-4c4f-957e-6e950a7cdf98",
    "created": null,
    "updated": null,
    "traceTypes": [],
    "operationTypes": [
      "CHAT"
    ],
    "traceName": null,
    "agent": "openclaw-c50833a3-3b91-4111-8a79-9dbcd8d294d3",
    "squadId": null,
    "startTime": "2026-09-25T05:35:39.479Z",
    "endTime": "2026-09-25T05:35:40.520Z",
    "traceDuration": 1041,
    "status": "SUCCESS",
    "transactionCount": 1,
    "errorCount": 0,
    "models": [
      "claude-sonnet-4-6"
    ],
    "providers": [
      "anthropic"
    ],
    "inputTokens": 74,
    "outputTokens": 5,
    "totalTokens": 10074,
    "totalCost": 0.03777825,
    "environment": null
  }
]`

// liveTraceEmptyPageJSON is the verbatim response the dev platform returns
// for a traces list with no rows: a page and no `_embedded`.
const liveTraceEmptyPageJSON = `{"page":{"number":0,"size":20,"totalElements":0,"totalPages":0}}`

// The ids of the three live rows, in capture order.
const (
	liveTraceNewest    = "20261002_021228_a0bfe9"
	liveTraceNullAgent = "00dddc56-c05a-4b10-840f-e59c2b3b74e9"
	liveTraceMillis    = "666d4e3e-16ee-4c4f-957e-6e950a7cdf98"
)

const tracesListPath = "/v2/api/sources/metrics/ai/traces"

// liveTraceRows decodes the live rows afresh, so no test shares a map with
// another.
func liveTraceRows(t *testing.T) []map[string]interface{} {
	t.Helper()
	var rows []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(liveTraceRowsJSON), &rows))
	require.Len(t, rows, 3)
	return rows
}

// traceRowLike copies base and sets each key of changes. A key base does not
// already have fails the test, so no fixture invents a field name.
func traceRowLike(t *testing.T, base map[string]interface{}, changes map[string]interface{}) map[string]interface{} {
	t.Helper()
	raw, err := json.Marshal(base)
	require.NoError(t, err)
	var row map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &row))
	for k, v := range changes {
		if _, ok := row[k]; !ok {
			t.Fatalf("traceRowLike: %q is not a key of the live row", k)
		}
		row[k] = v
	}
	return row
}

// tracesStub stands in for the traces list endpoint as the live platform
// behaves: it ignores every query key except `page`, so it returns rows
// outside any window the command asks for, and only the command's own filter
// can keep them out of the output.
//
// When clock is set, the stub also honours `period` as the live API does:
// counted back from clock at each request, so a row that started before
// clock minus the period's span is never sent. A zero clock leaves the
// period ignored.
type tracesStub struct {
	mu       sync.Mutex
	t        *testing.T
	pages    [][]map[string]interface{}
	requests []stubRequest
	clock    time.Time
}

// stubPeriodSpans maps the periods the period-honouring stub serves to their
// spans. A period outside it is a test error, so no test passes on a period
// it never meant to send.
var stubPeriodSpans = map[string]time.Duration{
	"TWENTY_FOUR_HOURS": 24 * time.Hour,
	"SEVEN_DAYS":        7 * 24 * time.Hour,
}

// newPeriodHonoringTracesStub starts a stub serving rows as one page, and
// closes it when the test ends. It stands in for the live API, which counts
// the period back from its own clock at each request; here that clock is
// clock, set by the test to a time other than the client's.
func newPeriodHonoringTracesStub(t *testing.T, clock time.Time, rows []map[string]interface{}) (*tracesStub, *httptest.Server) {
	t.Helper()
	s := &tracesStub{t: t, pages: [][]map[string]interface{}{rows}, clock: clock}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	return s, srv
}

// inPeriod returns, in order, the rows whose startTime is not before the
// stub's clock minus the span of the request's period.
func (s *tracesStub) inPeriod(r *http.Request, rows []map[string]interface{}) []map[string]interface{} {
	period := r.URL.Query().Get("period")
	span, ok := stubPeriodSpans[period]
	if !ok {
		s.t.Errorf("traces stub: period %q is not one the period-honouring stub serves", period)
		return []map[string]interface{}{}
	}
	start := s.clock.Add(-span)
	kept := []map[string]interface{}{}
	for _, row := range rows {
		started, err := time.Parse(time.RFC3339, str(row, "startTime"))
		if err != nil || started.Before(start) {
			continue
		}
		kept = append(kept, row)
	}
	return kept
}

// newTracesStub starts a stub serving pages in order, and closes it when the
// test ends. With no rows at all it answers the live empty page.
func newTracesStub(t *testing.T, pages ...[]map[string]interface{}) (*tracesStub, *httptest.Server) {
	t.Helper()
	s := &tracesStub{t: t, pages: pages}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	return s, srv
}

func (s *tracesStub) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, stubRequest{method: r.Method, path: r.URL.Path, rawQuery: r.URL.RawQuery})
	if r.URL.Path != tracesListPath {
		s.t.Errorf("traces stub: unexpected path %s", r.URL.Path)
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")

	total := 0
	for _, p := range s.pages {
		total += len(p)
	}
	if total == 0 {
		fmt.Fprint(w, liveTraceEmptyPageJSON)
		return
	}

	page := 0
	if v := r.URL.Query().Get("page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			s.t.Errorf("traces stub: bad page %q", v)
		} else {
			page = n
		}
	}
	rows := []map[string]interface{}{}
	if page < len(s.pages) && s.pages[page] != nil {
		rows = s.pages[page]
	}
	if !s.clock.IsZero() {
		rows = s.inPeriod(r, rows)
	}
	writeJSON(s.t, w, map[string]interface{}{
		"_embedded": map[string]interface{}{"aITraceResourceList": rows},
		"page": map[string]interface{}{
			"size":          len(rows),
			"totalElements": total,
			"totalPages":    len(s.pages),
			"number":        page,
		},
	})
}

func (s *tracesStub) recorded() []stubRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]stubRequest(nil), s.requests...)
}

// listQueries returns what the command chose to send on each request, without
// the keys the client adds to every request.
func (s *tracesStub) listQueries(t *testing.T) []url.Values {
	t.Helper()
	reqs := s.recorded()
	out := make([]url.Values, len(reqs))
	for i, r := range reqs {
		out[i] = filteredQuery(r.parsed(t))
	}
	return out
}

// requestCount returns the number of requests the stub received.
func (s *tracesStub) requestCount() int {
	return len(s.recorded())
}

// pagesRequested returns the page value of each request, in order.
func (s *tracesStub) pagesRequested(t *testing.T) []string {
	t.Helper()
	reqs := s.recorded()
	out := make([]string, len(reqs))
	for i, r := range reqs {
		out[i] = r.parsed(t).Query().Get("page")
	}
	return out
}

// setTraceClock sets the clock the trace window is computed from for one
// test, and restores it when the test ends.
func setTraceClock(t *testing.T, now time.Time) {
	t.Helper()
	prev := nowUTC
	nowUTC = func() time.Time { return now }
	t.Cleanup(func() { nowUTC = prev })
}

// runTraces runs `metrics traces` with args against srv and returns what the
// command wrote to stdout and stderr.
func runTraces(t *testing.T, srv *httptest.Server, jsonMode bool, args ...string) (string, string, error) {
	t.Helper()
	prevClient, prevOutput := cmd.APIClient, cmd.Output
	t.Cleanup(func() { cmd.APIClient, cmd.Output = prevClient, prevOutput })

	var out, errOut bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&out, &errOut, jsonMode, false)

	c := newTracesCmd()
	c.SilenceUsage = true
	c.SilenceErrors = true
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs(args)
	err := c.Execute()
	return out.String(), errOut.String(), err
}

// TestTracesWindowFiltersIgnoringStub is the window end to end: the server
// ignores the window, so the command must fetch every page of the covering
// period and drop the row that started before --from.
func TestTracesWindowFiltersIgnoringStub(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-09-01T00:00:00Z", "")
	rows := liveTraceRows(t)
	pages := [][]map[string]interface{}{{rows[0]}, {rows[1]}, {rows[2]}}

	stub, srv := newTracesStub(t, pages...)
	stdout, _, err := runTraces(t, srv, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"0", "1", "2"}, stub.pagesRequested(t),
		"the window filter needs every page of the period")
	for i, q := range stub.listQueries(t) {
		assert.Equal(t, url.Values{"period": {"NINETY_DAYS"}}, q, "request %d", i)
	}
	assert.Equal(t, []string{liveTraceNewest, liveTraceMillis}, jsonIDs(t, stdout),
		"only the traces that started at or after --from, in server order")

	_, srv = newTracesStub(t, pages...)
	stdout, _, err = runTraces(t, srv, false)
	require.NoError(t, err)
	assert.Contains(t, stdout, liveTraceNewest)
	assert.Contains(t, stdout, liveTraceMillis)
	assert.NotContains(t, stdout, liveTraceNullAgent,
		"the trace that started before --from must not be shown")
}

// TestTracesTableFromLiveCapture renders the live rows: one table row per
// server row, nothing grouped, and blank cells for null values.
func TestTracesTableFromLiveCapture(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")

	_, srv := newTracesStub(t, liveTraceRows(t))
	stdout, _, err := runTraces(t, srv, false)
	require.NoError(t, err)
	for _, h := range tracesTableDef.Headers {
		assert.Contains(t, stdout, h)
	}
	assert.Equal(t, 2, strings.Count(stdout, liveTraceNewest),
		"the newest trace's id fills its ID cell and, as its squadId, its Squad cell")
	assert.Equal(t, 1, strings.Count(stdout, liveTraceNullAgent))
	assert.Equal(t, 1, strings.Count(stdout, liveTraceMillis))
	for _, want := range []string{
		"2026-10-02 02:12:37 UTC", "SUCCESS", "gpt-4o-mini", "18,576", "Hermes",
		"claude-sonnet-4-6", "10,074", "1,500", "$0.002796",
	} {
		assert.Contains(t, stdout, want)
	}
	assert.NotContains(t, stdout, "<nil>", "a null agent or squadId renders as a blank cell")

	_, srv = newTracesStub(t, liveTraceRows(t))
	stdout, _, err = runTraces(t, srv, true)
	require.NoError(t, err)
	var got []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
	assert.Equal(t, liveTraceRows(t), got, "--json prints the server rows unchanged")
}

func TestTracesHeadersEndWithSquad(t *testing.T) {
	assert.Equal(t, "Squad", tracesTableDef.Headers[len(tracesTableDef.Headers)-1])
}

// runTracesWithFields runs `metrics traces` with args against srv, under a
// formatter carrying the --fields list, and returns stdout and the
// invocation's field verdict.
func runTracesWithFields(t *testing.T, srv *httptest.Server, jsonMode bool, fields []string, args ...string) (string, error) {
	t.Helper()
	prevClient, prevOutput := cmd.APIClient, cmd.Output
	t.Cleanup(func() { cmd.APIClient, cmd.Output = prevClient, prevOutput })

	var out, errOut bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&out, &errOut, jsonMode, false)
	cmd.Output.SetFields(fields)

	c := newTracesCmd()
	c.SilenceUsage = true
	c.SilenceErrors = true
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs(args)
	require.NoError(t, c.Execute())
	return out.String(), cmd.Output.CheckFields()
}

// TestTracesFieldsMatchKeys: every header but Squad normalises to the
// response key its column shows, so a header, its key and any spelling that
// normalises alike select the same one column in the table, and each header
// selects exactly its one key under --json.
func TestTracesFieldsMatchKeys(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "", "")
	assert.Equal(t, []string{
		"ID", "Start Time", "Status", "Models", "Total Tokens", "Error Count", "Total Cost", "Agent", "Squad",
	}, tracesTableDef.Headers)

	table := func(t *testing.T, field string) [][]string {
		t.Helper()
		_, srv := newTracesStub(t, liveTraceRows(t))
		stdout, verdict := runTracesWithFields(t, srv, false, []string{field})
		require.NoError(t, verdict, "--fields %q", field)
		return fieldsTableRows(stdout)
	}
	for _, field := range []string{"Total Cost", "totalCost", "total-cost"} {
		t.Run("table "+field, func(t *testing.T) {
			assert.Equal(t, [][]string{{"Total Cost"}, {"$0.002796"}}, table(t, field))
		})
	}
	t.Run("table id", func(t *testing.T) {
		assert.Equal(t, [][]string{{"ID"}, {liveTraceNewest}}, table(t, "id"))
	})
	t.Run("table errorCount", func(t *testing.T) {
		assert.Equal(t, [][]string{{"Error Count"}, {"0"}}, table(t, "errorCount"))
	})

	for _, h := range tracesTableDef.Headers {
		if h == "Squad" {
			continue
		}
		t.Run("json "+h, func(t *testing.T) {
			_, srv := newTracesStub(t, liveTraceRows(t))
			stdout, verdict := runTracesWithFields(t, srv, true, []string{h})
			require.NoError(t, verdict, "--fields %q under --json", h)
			var got []map[string]interface{}
			require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
			require.Len(t, got, 1)
			assert.Len(t, got[0], 1, "--fields %q selects exactly one key: %v", h, got[0])
		})
	}
}

// traceWindowRefusal is one --from/--to pair the command must refuse before
// any request, and the flag its message must name.
type traceWindowRefusal struct {
	name, from, to, flag, value string
}

// traceWindowRefusals are every window planTraceWindow refuses at
// traceTestNow.
var traceWindowRefusals = []traceWindowRefusal{
	{"from beyond twelve months", "2025-10-01T00:00:00Z", "", "--from", "2025-10-01T00:00:00Z"},
	{"from a minute past the 365-day reach", "2025-10-02T12:09:00Z", "", "--from", "2025-10-02T12:09:00Z"},
	{"from in the future", "2026-10-03T00:00:00Z", "", "--from", "2026-10-03T00:00:00Z"},
	{"from equal to to", "2026-09-20T00:00:00Z", "2026-09-20T00:00:00Z", "--from", "2026-09-20T00:00:00Z"},
	{"from after to", "2026-09-30T00:00:00Z", "2026-09-20T00:00:00Z", "--from", "2026-09-30T00:00:00Z"},
	{"to alone beyond twelve months", "", "2025-09-01T00:00:00Z", "--to", "2025-09-01T00:00:00Z"},
	{"from not RFC 3339", "yesterday", "", "--from", "yesterday"},
	{"to not RFC 3339", "", "soon", "--to", "soon"},
}

func TestPlanTraceWindow(t *testing.T) {
	mustTime := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339, s)
		require.NoError(t, err)
		return v
	}
	for _, tc := range []struct {
		name, from, to, period string
		wantFrom, wantTo       time.Time
	}{
		{"no flags: the last 24 hours, open at the top, asked for with the margin", "", "", "SEVEN_DAYS",
			traceTestNow.Add(-24 * time.Hour), time.Time{}},
		{"from a month back", "2026-09-01T00:00:00Z", "", "NINETY_DAYS",
			mustTime("2026-09-01T00:00:00Z"), time.Time{}},
		{"from exactly 24 hours back, pushed past a day by the margin", "2026-10-01T12:00:00Z", "", "SEVEN_DAYS",
			mustTime("2026-10-01T12:00:00Z"), time.Time{}},
		{"from 23h50m back, exactly a day with the margin", "2026-10-01T12:10:00Z", "", "TWENTY_FOUR_HOURS",
			mustTime("2026-10-01T12:10:00Z"), time.Time{}},
		{"to alone: the widest period", "", "2026-09-26T00:00:00Z", "TWELVE_MONTHS",
			time.Time{}, mustTime("2026-09-26T00:00:00Z")},
		{"from 364 days 23h50m back: 365 days with the margin", "2025-10-02T12:10:00Z", "", "TWELVE_MONTHS",
			mustTime("2025-10-02T12:10:00Z"), time.Time{}},
		{"both bounds: 12.5 days plus the margin", "2026-09-20T00:00:00Z", "2026-09-30T00:00:00Z", "THIRTY_DAYS",
			mustTime("2026-09-20T00:00:00Z"), mustTime("2026-09-30T00:00:00Z")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, err := planTraceWindow(traceTestNow, tc.from, tc.to, false)
			require.NoError(t, err)
			assert.Equal(t, tc.period, w.period)
			assert.True(t, w.filtered, "every window filters on startTime")
			assert.True(t, tc.wantFrom.Equal(w.from), "from: want %v, got %v", tc.wantFrom, w.from)
			assert.True(t, tc.wantTo.Equal(w.to), "to: want %v, got %v", tc.wantTo, w.to)
		})
	}

	// An id lookup with no window searches the widest period and filters no
	// startTime; with --from the window applies as usual.
	for _, tc := range []struct {
		name, from, to, period string
		filtered               bool
		wantFrom               time.Time
	}{
		{"id lookup, no flags: the widest period, no startTime filter", "", "", "TWELVE_MONTHS", false, time.Time{}},
		{"id lookup with from: the covering period and the window", "2026-09-01T00:00:00Z", "", "NINETY_DAYS", true,
			mustTime("2026-09-01T00:00:00Z")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, err := planTraceWindow(traceTestNow, tc.from, tc.to, true)
			require.NoError(t, err)
			assert.Equal(t, tc.period, w.period)
			assert.Equal(t, tc.filtered, w.filtered)
			assert.True(t, tc.wantFrom.Equal(w.from), "from: want %v, got %v", tc.wantFrom, w.from)
			assert.True(t, w.to.IsZero(), "to: want open, got %v", w.to)
		})
	}

	for _, tc := range traceWindowRefusals {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			_, err := planTraceWindow(traceTestNow, tc.from, tc.to, false)
			var valErr *apierrors.ValidationError
			require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
			assert.Contains(t, valErr.Message, tc.flag)
			assert.Contains(t, valErr.Message, tc.value)
		})
	}
}

// TestTracesQuery pins exactly what each flag shape sends: the period and
// nothing else the command chose.
func TestTracesQuery(t *testing.T) {
	for _, tc := range []struct {
		name, from, to, period string
	}{
		{"no window flags", "", "", "SEVEN_DAYS"},
		{"from a month back", "2026-09-01T00:00:00Z", "", "NINETY_DAYS"},
		{"from exactly 24 hours back", "2026-10-01T12:00:00Z", "", "SEVEN_DAYS"},
		{"to alone", "", "2026-09-26T00:00:00Z", "TWELVE_MONTHS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTraceClock(t, traceTestNow)
			setWindow(t, tc.from, tc.to)
			stub, srv := newTracesStub(t, liveTraceRows(t))
			_, _, err := runTraces(t, srv, true)
			require.NoError(t, err)
			queries := stub.listQueries(t)
			require.NotEmpty(t, queries)
			for i, q := range queries {
				assert.Equal(t, url.Values{"period": {tc.period}}, q,
					"request %d: only the period is sent; the API ignores startDate and endDate", i)
			}
		})
	}
}

// TestTracesDefaultWindow: with neither flag only the traces that started in
// the last 24 hours are shown. The period sent is SEVEN_DAYS, not
// TWENTY_FOUR_HOURS: the API counts the period back from its own clock, so
// the span asked for is 24 hours plus the clock margin, and only the
// seven-day period covers that.
func TestTracesDefaultWindow(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "", "")
	stub, srv := newTracesStub(t, liveTraceRows(t))
	stdout, _, err := runTraces(t, srv, true)
	require.NoError(t, err)
	assert.Equal(t, []string{liveTraceNewest}, jsonIDs(t, stdout))
	queries := stub.listQueries(t)
	require.NotEmpty(t, queries)
	for _, q := range queries {
		assert.Equal(t, url.Values{"period": {"SEVEN_DAYS"}}, q)
	}
}

// TestTracesDefaultWindowCompleteUnderServerLead runs the default window
// against an API whose clock is 5 minutes later than the client's. Asked for
// exactly 24 hours, that API would start its period at 12:05 on its own
// clock and never send the two rows at the window's start, 12:00 and 12:01,
// which no client filter could restore. Asked for 24 hours plus the margin,
// it sends them, and the client filter drops only the row one second before
// the window.
func TestTracesDefaultWindowCompleteUnderServerLead(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "", "")
	base := liveTraceRows(t)[0]
	row := func(id, startTime string) map[string]interface{} {
		return traceRowLike(t, base, map[string]interface{}{"id": id, "startTime": startTime})
	}
	rows := []map[string]interface{}{
		base,
		row("edge-in", "2026-10-01T12:01:00Z"),
		row("at-window-start", "2026-10-01T12:00:00Z"),
		row("before-window", "2026-10-01T11:59:59Z"),
	}

	stub, srv := newPeriodHonoringTracesStub(t, traceTestNow.Add(5*time.Minute), rows)
	stdout, _, err := runTraces(t, srv, true)
	require.NoError(t, err)
	assert.Equal(t, []string{liveTraceNewest, "edge-in", "at-window-start"}, jsonIDs(t, stdout),
		"every trace that started in the last 24 hours on the client's clock, in server order")
	queries := stub.listQueries(t)
	require.NotEmpty(t, queries)
	for i, q := range queries {
		assert.Equal(t, "SEVEN_DAYS", q.Get("period"), "request %d", i)
	}
}

// TestTracesDefaultMatchesExplicitFrom: the default window is the window an
// explicit --from of exactly 24 hours ago gives, so the two answer alike.
func TestTracesDefaultMatchesExplicitFrom(t *testing.T) {
	def, err := planTraceWindow(traceTestNow, "", "", false)
	require.NoError(t, err)
	explicit, err := planTraceWindow(traceTestNow, traceTestNow.Add(-24*time.Hour).Format(time.RFC3339), "", false)
	require.NoError(t, err)

	assert.Equal(t, "SEVEN_DAYS", def.period)
	assert.Equal(t, explicit.period, def.period)
	assert.True(t, explicit.from.Equal(def.from), "from: default %v, explicit %v", def.from, explicit.from)
	assert.True(t, def.to.IsZero(), "default to: want open, got %v", def.to)
	assert.True(t, explicit.to.IsZero(), "explicit to: want open, got %v", explicit.to)
	assert.True(t, def.filtered)
	assert.True(t, explicit.filtered)
}

// TestTracesReachRefusalNamesLimit: a window beyond the reach is refused
// with the real limit, 365 days, and for --from the margin taken off it.
func TestTracesReachRefusalNamesLimit(t *testing.T) {
	var valErr *apierrors.ValidationError

	_, err := planTraceWindow(traceTestNow, "2025-10-02T12:09:00Z", "", false)
	require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
	assert.Contains(t, valErr.Message, "365 days")
	assert.Contains(t, valErr.Message, "10-minute")

	_, err = planTraceWindow(traceTestNow, "", "2025-09-01T00:00:00Z", false)
	require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
	assert.Contains(t, valErr.Message, "365 days")
}

// TestTracesHelpStatesWindow: the help states the default window, the
// margin, the period the default asks for, how far --to alone reaches and
// the 365-day limit. Line breaks are folded to spaces before matching.
func TestTracesHelpStatesWindow(t *testing.T) {
	long := strings.Join(strings.Fields(newTracesCmd().Long), " ")
	for _, want := range []string{
		"last 24 hours", "10-minute margin", "seven days",
		"back to twelve months before now", "365 days",
	} {
		assert.Contains(t, long, want)
	}
	assert.NotContains(t, long, "With only --to it searches the twelve months before --to.",
		"--to alone is counted back from now, not from --to")
}

// TestTracesWindowBoundaries pins the half-open window: the start is
// included, the end is not.
func TestTracesWindowBoundaries(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-09-20T00:00:00Z", "2026-09-30T00:00:00Z")
	base := liveTraceRows(t)[0]
	row := func(id, startTime string) map[string]interface{} {
		return traceRowLike(t, base, map[string]interface{}{"id": id, "startTime": startTime})
	}
	_, srv := newTracesStub(t, []map[string]interface{}{
		row("at-from", "2026-09-20T00:00:00Z"),
		row("before-from", "2026-09-19T23:59:59Z"),
		row("before-to", "2026-09-29T23:59:59Z"),
		row("millis-before-to", "2026-09-29T23:59:59.999Z"),
		row("at-to", "2026-09-30T00:00:00Z"),
	})
	stdout, _, err := runTraces(t, srv, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"at-from", "before-to", "millis-before-to"}, jsonIDs(t, stdout))
}

// TestTracesToOnly: --to alone searches the widest period and keeps the
// traces that started before --to.
func TestTracesToOnly(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "", "2026-09-26T00:00:00Z")
	stub, srv := newTracesStub(t, liveTraceRows(t))
	stdout, _, err := runTraces(t, srv, true)
	require.NoError(t, err)
	for _, q := range stub.listQueries(t) {
		assert.Equal(t, "TWELVE_MONTHS", q.Get("period"))
	}
	assert.Equal(t, []string{liveTraceNullAgent, liveTraceMillis}, jsonIDs(t, stdout))
}

// TestTracesWindowRefused runs every refused window through the command:
// exit 4, no request, nothing on stdout. It runs the traces leaf alone,
// without metrics.Cmd's hook; TestTracesWindowRefusedThroughMetricsCmd runs
// the same rows through that hook, in the order the binary uses.
func TestTracesWindowRefused(t *testing.T) {
	for _, tc := range traceWindowRefusals {
		t.Run(tc.name, func(t *testing.T) {
			setTraceClock(t, traceTestNow)
			setWindow(t, tc.from, tc.to)
			stub, srv := newTracesStub(t, liveTraceRows(t))
			stdout, _, err := runTraces(t, srv, false)
			require.Error(t, err)
			assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
			var valErr *apierrors.ValidationError
			require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
			assert.Contains(t, valErr.Message, tc.flag)
			assert.Equal(t, 0, stub.requestCount(), "refused before any request")
			assert.Empty(t, stdout)
		})
	}
}

// TestTracesSkewMargin pins where the 10-minute margin moves the period.
func TestTracesSkewMargin(t *testing.T) {
	for _, tc := range []struct {
		from, period string
	}{
		{"2026-10-01T12:00:00Z", "SEVEN_DAYS"},
		{"2026-10-01T12:10:00Z", "TWENTY_FOUR_HOURS"},
		{"2026-10-01T12:11:00Z", "TWENTY_FOUR_HOURS"},
	} {
		t.Run(tc.from, func(t *testing.T) {
			setTraceClock(t, traceTestNow)
			setWindow(t, tc.from, "")
			stub, srv := newTracesStub(t, liveTraceRows(t))
			_, _, err := runTraces(t, srv, true)
			require.NoError(t, err)
			queries := stub.listQueries(t)
			require.NotEmpty(t, queries)
			for _, q := range queries {
				assert.Equal(t, tc.period, q.Get("period"))
			}
		})
	}
}

// TestTracesWindowForcesFetchAll: an explicit --page or --page-size cannot
// narrow the fetch, because the window filter must see every page of the
// period.
func TestTracesWindowForcesFetchAll(t *testing.T) {
	for _, args := range [][]string{
		{"--page", "0", "--page-size", "1"},
		{"--page", "2"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			setTraceClock(t, traceTestNow)
			setWindow(t, "2026-08-01T00:00:00Z", "")
			rows := liveTraceRows(t)
			stub, srv := newTracesStub(t,
				[]map[string]interface{}{rows[0]},
				[]map[string]interface{}{rows[1]},
				[]map[string]interface{}{rows[2]})
			stdout, _, err := runTraces(t, srv, true, args...)
			require.NoError(t, err)
			assert.Equal(t, []string{"0", "1", "2"}, stub.pagesRequested(t),
				"every page of the period is fetched whatever --page says")
			assert.Equal(t, []string{liveTraceNewest, liveTraceNullAgent, liveTraceMillis}, jsonIDs(t, stdout))
		})
	}
}

// TestTracesDedupe: a trace that arrives while the pages are fetched pushes
// rows down one place, so page 1 repeats page 0's last row. It is shown once,
// at its first position.
func TestTracesDedupe(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	rows := liveTraceRows(t)
	pages := [][]map[string]interface{}{{rows[0], rows[2]}, {rows[2], rows[1]}}

	_, srv := newTracesStub(t, pages...)
	stdout, _, err := runTraces(t, srv, true)
	require.NoError(t, err)
	assert.Equal(t, []string{liveTraceNewest, liveTraceMillis, liveTraceNullAgent}, jsonIDs(t, stdout))

	_, srv = newTracesStub(t, pages...)
	stdout, _, err = runTraces(t, srv, false)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(stdout, liveTraceMillis), "a repeated trace is shown once")

	t.Run("rows with no id are never merged", func(t *testing.T) {
		base := liveTraceRows(t)[0]
		a := traceRowLike(t, base, map[string]interface{}{"id": "", "agent": "first"})
		b := traceRowLike(t, base, map[string]interface{}{"id": "", "agent": "second"})
		_, srv := newTracesStub(t, []map[string]interface{}{a}, []map[string]interface{}{b})
		stdout, _, err := runTraces(t, srv, true)
		require.NoError(t, err)
		var got []map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
		require.Len(t, got, 2)
		assert.Equal(t, "first", got[0]["agent"])
		assert.Equal(t, "second", got[1]["agent"])
	})

	t.Run("ids are compared byte for byte", func(t *testing.T) {
		base := liveTraceRows(t)[0]
		_, srv := newTracesStub(t, []map[string]interface{}{
			traceRowLike(t, base, map[string]interface{}{"id": "abc"}),
			traceRowLike(t, base, map[string]interface{}{"id": "ABC"}),
			traceRowLike(t, base, map[string]interface{}{"id": " abc"}),
			traceRowLike(t, base, map[string]interface{}{"id": "abc"}),
		})
		stdout, _, err := runTraces(t, srv, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"abc", "ABC", " abc"}, jsonIDs(t, stdout),
			"no case folding or trimming: only the exact repeat is dropped")
	})
}

// TestTracesKeepsServerOrder: rows print in the order the server returned
// them; the command never re-sorts.
func TestTracesKeepsServerOrder(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	rows := liveTraceRows(t)
	_, srv := newTracesStub(t, []map[string]interface{}{rows[2], rows[0], rows[1]})
	stdout, _, err := runTraces(t, srv, true)
	require.NoError(t, err)
	assert.Equal(t, []string{liveTraceMillis, liveTraceNewest, liveTraceNullAgent}, jsonIDs(t, stdout))
}

// sgr matches the colour codes the table renderer itself writes.
var sgr = regexp.MustCompile("\x1b\\[[0-9;]*m")

// traceTableRows returns the cells of each data row of a rendered traces
// table, without the renderer's colour codes, keyed by the row's ID column.
func traceTableRows(t *testing.T, stdout string) map[string][]string {
	t.Helper()
	rows := map[string][]string{}
	header := true
	for _, line := range strings.Split(sgr.ReplaceAllString(stdout, ""), "\n") {
		if !strings.HasPrefix(line, "│") {
			continue
		}
		if header {
			header = false
			continue
		}
		parts := strings.Split(strings.Trim(line, "│"), "│")
		cells := make([]string, len(parts))
		for i, p := range parts {
			cells[i] = strings.TrimSpace(p)
		}
		require.Len(t, cells, len(tracesTableDef.Headers), "row: %q", line)
		rows[cells[0]] = cells
	}
	return rows
}

// traceColumn returns the index of a traces table header.
func traceColumn(t *testing.T, header string) int {
	t.Helper()
	for i, h := range tracesTableDef.Headers {
		if h == header {
			return i
		}
	}
	t.Fatalf("no %q column", header)
	return -1
}

// TestTracesUnreadableStartTime: under a window, a row whose startTime is
// missing, empty or not RFC 3339 cannot be shown to be inside it.
func TestTracesUnreadableStartTime(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	live := liveTraceRows(t)
	base := live[0]
	rows := []map[string]interface{}{
		traceRowLike(t, base, map[string]interface{}{"id": "no-start", "startTime": nil}),
		traceRowLike(t, base, map[string]interface{}{"id": "empty-start", "startTime": ""}),
		traceRowLike(t, base, map[string]interface{}{"id": "bad-start", "startTime": "yesterday"}),
	}
	rows = append(rows, live...)

	_, srv := newTracesStub(t, rows)
	stdout, _, err := runTraces(t, srv, true)
	require.NoError(t, err)
	assert.Equal(t, []string{liveTraceNewest, liveTraceNullAgent, liveTraceMillis}, jsonIDs(t, stdout))

	_, srv = newTracesStub(t, rows)
	stdout, _, err = runTraces(t, srv, false)
	require.NoError(t, err)
	for _, id := range []string{"no-start", "empty-start", "bad-start"} {
		assert.NotContains(t, stdout, id)
	}
}

// TestTracesStatusCells: the statuses the live capture never showed render
// their text and their error count.
func TestTracesStatusCells(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	base := liveTraceRows(t)[0]
	_, srv := newTracesStub(t, []map[string]interface{}{
		traceRowLike(t, base, map[string]interface{}{"id": "partial-1", "status": "PARTIAL", "errorCount": 1}),
		traceRowLike(t, base, map[string]interface{}{"id": "failed-3", "status": "FAILED", "errorCount": 3}),
	})
	stdout, _, err := runTraces(t, srv, false)
	require.NoError(t, err)
	rows := traceTableRows(t, stdout)
	status, errs := traceColumn(t, "Status"), traceColumn(t, "Error Count")
	require.Contains(t, rows, "partial-1")
	require.Contains(t, rows, "failed-3")
	assert.Equal(t, "PARTIAL", rows["partial-1"][status])
	assert.Equal(t, "1", rows["partial-1"][errs])
	assert.Equal(t, "FAILED", rows["failed-3"][status])
	assert.Equal(t, "3", rows["failed-3"][errs])
}

// TestTracesNullCells: a null agent, a null squadId and an empty models
// array render blank cells.
func TestTracesNullCells(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	nullAgent := liveTraceRows(t)[1]
	noModels := traceRowLike(t, nullAgent, map[string]interface{}{"id": "no-models", "models": []interface{}{}})

	_, srv := newTracesStub(t, []map[string]interface{}{nullAgent, noModels})
	stdout, _, err := runTraces(t, srv, false)
	require.NoError(t, err)
	assert.NotContains(t, stdout, "<nil>")
	assert.NotContains(t, stdout, "[]")
	rows := traceTableRows(t, stdout)
	require.Contains(t, rows, liveTraceNullAgent)
	require.Contains(t, rows, "no-models")
	agent, squad, models := traceColumn(t, "Agent"), traceColumn(t, "Squad"), traceColumn(t, "Models")
	assert.Empty(t, rows[liveTraceNullAgent][agent])
	assert.Empty(t, rows[liveTraceNullAgent][squad])
	assert.Equal(t, "gpt-4o", rows[liveTraceNullAgent][models])
	assert.Empty(t, rows["no-models"][models])
}

// TestTracesControlCharsStripped: a server string cannot carry an escape
// sequence into the terminal, and --json keeps the server's value exactly.
func TestTracesControlCharsStripped(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	const agent = "evil\x1b[31mred\x07"
	row := traceRowLike(t, liveTraceRows(t)[0], map[string]interface{}{
		"id": "ctl-1", "agent": agent, "status": "SUC\u009bCESS",
	})

	_, srv := newTracesStub(t, []map[string]interface{}{row})
	stdout, _, err := runTraces(t, srv, false)
	require.NoError(t, err)
	// The renderer writes its own colour codes, so ESC is not asserted
	// absent everywhere: only that none follows the server's text.
	assert.Contains(t, stdout, "evil[31mred")
	assert.Contains(t, stdout, "SUCCESS")
	assert.NotContains(t, stdout, "evil\x1b")
	assert.NotContains(t, stdout, "\x07")
	assert.NotContains(t, stdout, "\u009b")

	_, srv = newTracesStub(t, []map[string]interface{}{row})
	stdout, _, err = runTraces(t, srv, true)
	require.NoError(t, err)
	var got []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
	require.Len(t, got, 1)
	assert.Equal(t, agent, got[0]["agent"], "--json keeps the server's value")
	assert.Equal(t, "SUC\u009bCESS", got[0]["status"])
}

// TestTracesEmpty: the live empty page, and a window that admits no row,
// print the empty state.
func TestTracesEmpty(t *testing.T) {
	setTraceClock(t, traceTestNow)
	for _, tc := range []struct {
		name, from string
		pages      [][]map[string]interface{}
	}{
		{"the live empty page", "2026-08-01T00:00:00Z", nil},
		{"no row inside the window", "2026-10-02T06:00:00Z", [][]map[string]interface{}{liveTraceRows(t)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setWindow(t, tc.from, "")
			_, srv := newTracesStub(t, tc.pages...)
			stdout, _, err := runTraces(t, srv, false)
			require.NoError(t, err)
			assert.Equal(t, "No traces found.", strings.TrimSpace(stdout))

			_, srv = newTracesStub(t, tc.pages...)
			stdout, _, err = runTraces(t, srv, true)
			require.NoError(t, err)
			assert.Equal(t, "[]", strings.TrimSpace(stdout))
		})
	}
}

// TestTracesSingleRow: a window that admits one trace prints a one-row table
// and a one-element array.
func TestTracesSingleRow(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "", "")
	_, srv := newTracesStub(t, liveTraceRows(t))
	stdout, _, err := runTraces(t, srv, false)
	require.NoError(t, err)
	rows := traceTableRows(t, stdout)
	assert.Len(t, rows, 1)
	assert.Contains(t, rows, liveTraceNewest)

	_, srv = newTracesStub(t, liveTraceRows(t))
	stdout, _, err = runTraces(t, srv, true)
	require.NoError(t, err)
	assert.Equal(t, []string{liveTraceNewest}, jsonIDs(t, stdout))
}

// TestTracesJSON: --json prints the admitted server rows unchanged.
func TestTracesJSON(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	_, srv := newTracesStub(t, liveTraceRows(t))
	stdout, _, err := runTraces(t, srv, true)
	require.NoError(t, err)
	var got []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
	assert.Equal(t, liveTraceRows(t), got)
}

// liveTracePages serves the three live rows one per page.
func liveTracePages(t *testing.T) [][]map[string]interface{} {
	t.Helper()
	rows := liveTraceRows(t)
	return [][]map[string]interface{}{{rows[0]}, {rows[1]}, {rows[2]}}
}

// TestTracesSquadIDFilterJSON: --squad-id keeps only the exact squadId,
// over every page.
func TestTracesSquadIDFilterJSON(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	stub, srv := newTracesStub(t, liveTracePages(t)...)
	stdout, _, err := runTraces(t, srv, true, "--squad-id", "20261002_021228_a0bfe9")
	require.NoError(t, err)
	assert.Equal(t, []string{"0", "1", "2"}, stub.pagesRequested(t))
	assert.Equal(t, []string{liveTraceNewest}, jsonIDs(t, stdout))

	_, srv = newTracesStub(t, liveTracePages(t)...)
	stdout, _, err = runTraces(t, srv, false, "--squad-id", "20261002_021228_a0bfe9")
	require.NoError(t, err)
	rows := traceTableRows(t, stdout)
	assert.Len(t, rows, 1)
	assert.Contains(t, rows, liveTraceNewest)
}

// TestTracesSquadIDNoMatch: a squad that matches nothing is the empty state,
// not an error.
func TestTracesSquadIDNoMatch(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	_, srv := newTracesStub(t, liveTracePages(t)...)
	stdout, _, err := runTraces(t, srv, false, "--squad-id", "no_match")
	require.NoError(t, err)
	assert.Equal(t, "No traces found.", strings.TrimSpace(stdout))
}

// TestTracesSquadColumnNonBlank: the Squad cell shows the captured squadId.
func TestTracesSquadColumnNonBlank(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	_, srv := newTracesStub(t, liveTraceRows(t))
	stdout, _, err := runTraces(t, srv, false)
	require.NoError(t, err)
	assert.Contains(t, stdout, "Squad")
	rows := traceTableRows(t, stdout)
	require.Contains(t, rows, liveTraceNewest)
	assert.Equal(t, "20261002_021228_a0bfe9", rows[liveTraceNewest][traceColumn(t, "Squad")])
}

// TestTracesTraceID: --trace-id with no window sends the widest period and
// the id, applies no startTime filter, and keeps only the row whose id is
// the argument byte for byte, against a stub that ignores the id.
func TestTracesTraceID(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "", "")
	page := func(t *testing.T) []map[string]interface{} {
		rows := liveTraceRows(t)
		near := traceRowLike(t, rows[0], map[string]interface{}{"id": liveTraceNewest + "-other"})
		return append(rows, near)
	}

	stub, srv := newTracesStub(t, page(t))
	stdout, _, err := runTraces(t, srv, true, "--trace-id", liveTraceNewest)
	require.NoError(t, err)
	queries := stub.listQueries(t)
	require.Len(t, queries, 1)
	assert.Equal(t, url.Values{"period": {"TWELVE_MONTHS"}, "traceId": {liveTraceNewest}}, queries[0],
		"an id lookup searches the widest period, not the last 24 hours")
	assert.Equal(t, []string{liveTraceNewest}, jsonIDs(t, stdout))

	_, srv = newTracesStub(t, page(t))
	stdout, _, err = runTraces(t, srv, false, "--trace-id", liveTraceNewest)
	require.NoError(t, err)
	rows := traceTableRows(t, stdout)
	assert.Len(t, rows, 1)
	assert.Contains(t, rows, liveTraceNewest)
	assert.NotContains(t, stdout, liveTraceNewest+"-other", "a near-miss id is not a match")

	t.Run("a trace older than the default window", func(t *testing.T) {
		_, srv := newTracesStub(t, page(t))
		stdout, _, err := runTraces(t, srv, true, "--trace-id", liveTraceNullAgent)
		require.NoError(t, err)
		assert.Equal(t, []string{liveTraceNullAgent}, jsonIDs(t, stdout),
			"a 36-day-old trace the 24-hour default would hide is found by its id")
	})
}

// TestTracesTraceIDWithFrom: with --from, --trace-id sends the covering
// period and the id, and the window still applies to the trace found.
func TestTracesTraceIDWithFrom(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-09-01T00:00:00Z", "")

	stub, srv := newTracesStub(t, liveTraceRows(t))
	stdout, _, err := runTraces(t, srv, false, "--trace-id", liveTraceNullAgent)
	require.NoError(t, err)
	queries := stub.listQueries(t)
	require.Len(t, queries, 1)
	assert.Equal(t, url.Values{"period": {"NINETY_DAYS"}, "traceId": {liveTraceNullAgent}}, queries[0])
	assert.Equal(t, "No traces found.", strings.TrimSpace(stdout),
		"the trace started 2026-08-27, before --from")

	_, srv = newTracesStub(t, liveTraceRows(t))
	stdout, _, err = runTraces(t, srv, true, "--trace-id", liveTraceMillis)
	require.NoError(t, err)
	assert.Equal(t, []string{liveTraceMillis}, jsonIDs(t, stdout))
}

// TestTracesTraceIDCaseSensitive: ids are opaque, so an upper-cased id
// matches nothing.
func TestTracesTraceIDCaseSensitive(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "", "")
	const upper = "20261002_021228_A0BFE9"

	_, srv := newTracesStub(t, liveTraceRows(t))
	stdout, _, err := runTraces(t, srv, false, "--trace-id", upper)
	require.NoError(t, err)
	assert.Equal(t, "No traces found.", strings.TrimSpace(stdout))

	_, srv = newTracesStub(t, liveTraceRows(t))
	stdout, _, err = runTraces(t, srv, true, "--trace-id", upper)
	require.NoError(t, err)
	assert.Equal(t, "[]", strings.TrimSpace(stdout))
}

// TestTracesTraceIDBlankRefused: an empty or whitespace-only id is refused
// before any request.
func TestTracesTraceIDBlankRefused(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "", "")
	for _, value := range []string{"", "   "} {
		t.Run(strconv.Quote(value), func(t *testing.T) {
			stub, srv := newTracesStub(t, liveTraceRows(t))
			stdout, _, err := runTraces(t, srv, false, "--trace-id", value)
			require.Error(t, err)
			assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
			var valErr *apierrors.ValidationError
			require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
			assert.Contains(t, valErr.Message, "--trace-id")
			assert.Equal(t, 0, stub.requestCount(), "refused before any request")
			assert.Empty(t, stdout)
		})
	}
}

// TestTracesTraceIDQueryEncoding: an id holding query metacharacters reaches
// the server as one traceId value, byte for byte.
func TestTracesTraceIDQueryEncoding(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "", "")
	const id = "a&b=c#d +e/f"

	stub, srv := newTracesStub(t, liveTraceRows(t))
	_, _, err := runTraces(t, srv, true, "--trace-id", id)
	require.NoError(t, err)
	reqs := stub.recorded()
	require.Len(t, reqs, 1)
	q := reqs[0].parsed(t).Query()
	assert.Equal(t, []string{id}, q["traceId"], "the id must arrive as one value, byte for byte")
	assert.Equal(t, id, q.Get("traceId"))
	assert.Equal(t, url.Values{"period": {"TWELVE_MONTHS"}, "traceId": {id}}, filteredQuery(reqs[0].parsed(t)),
		"no fragment of the id leaks into another key")
}

// TestTracesTraceIDUnreadableStartTime: an id lookup with no window filters
// no startTime, so a matching row whose startTime is unreadable is printed.
func TestTracesTraceIDUnreadableStartTime(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "", "")
	row := func(t *testing.T) []map[string]interface{} {
		return []map[string]interface{}{
			traceRowLike(t, liveTraceRows(t)[0], map[string]interface{}{"startTime": nil}),
		}
	}

	_, srv := newTracesStub(t, row(t))
	stdout, _, err := runTraces(t, srv, true, "--trace-id", liveTraceNewest)
	require.NoError(t, err)
	assert.Equal(t, []string{liveTraceNewest}, jsonIDs(t, stdout))

	_, srv = newTracesStub(t, row(t))
	stdout, _, err = runTraces(t, srv, false, "--trace-id", liveTraceNewest)
	require.NoError(t, err)
	assert.Contains(t, traceTableRows(t, stdout), liveTraceNewest)
}

// TestTracesAgent: --agent keeps only the rows whose agent is exactly the
// argument, and the agent is never sent: the API ignores it on this endpoint.
func TestTracesAgent(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	rows := liveTraceRows(t)
	rows = append(rows,
		traceRowLike(t, rows[0], map[string]interface{}{"id": "agent-ent", "agent": "Hermes-ent"}),
		traceRowLike(t, rows[0], map[string]interface{}{"id": "agent-lower", "agent": "hermes"}),
	)

	stub, srv := newTracesStub(t, rows)
	stdout, _, err := runTraces(t, srv, true, "--agent", "Hermes")
	require.NoError(t, err)
	assert.Equal(t, []string{liveTraceNewest}, jsonIDs(t, stdout),
		"Hermes-ent, hermes, the null agent and openclaw are not Hermes")
	queries := stub.listQueries(t)
	require.NotEmpty(t, queries)
	for i, q := range queries {
		assert.Equal(t, url.Values{"period": {"NINETY_DAYS"}}, q, "request %d: the agent is never sent", i)
	}
}

// TestTracesAgentBlankRefused: an empty or whitespace-only agent is refused
// before any request.
func TestTracesAgentBlankRefused(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "", "")
	for _, value := range []string{"", "   "} {
		t.Run(strconv.Quote(value), func(t *testing.T) {
			stub, srv := newTracesStub(t, liveTraceRows(t))
			stdout, _, err := runTraces(t, srv, false, "--agent", value)
			require.Error(t, err)
			assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
			var valErr *apierrors.ValidationError
			require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
			assert.Contains(t, valErr.Message, "--agent")
			assert.Equal(t, 0, stub.requestCount(), "refused before any request")
			assert.Empty(t, stdout)
		})
	}
}

// TestTracesAgentExactBytes: the agent is compared byte for byte, with no
// trimming and no case folding.
func TestTracesAgentExactBytes(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "2026-08-01T00:00:00Z", "")
	for _, value := range []string{"Hermes ", "hermes"} {
		t.Run(strconv.Quote(value), func(t *testing.T) {
			_, srv := newTracesStub(t, liveTraceRows(t))
			stdout, _, err := runTraces(t, srv, false, "--agent", value)
			require.NoError(t, err)
			assert.Equal(t, "No traces found.", strings.TrimSpace(stdout))

			_, srv = newTracesStub(t, liveTraceRows(t))
			stdout, _, err = runTraces(t, srv, true, "--agent", value)
			require.NoError(t, err)
			assert.Equal(t, "[]", strings.TrimSpace(stdout))
		})
	}

	_, srv := newTracesStub(t, liveTraceRows(t))
	stdout, _, err := runTraces(t, srv, true, "--agent", "openclaw-c50833a3-3b91-4111-8a79-9dbcd8d294d3")
	require.NoError(t, err)
	assert.Equal(t, []string{liveTraceMillis}, jsonIDs(t, stdout))
}

// TestTracesAgentCombined: --agent, --squad-id and --trace-id combine as AND
// over every page; the match sits on the last page, behind rows that pass
// some of the filters but not all.
func TestTracesAgentCombined(t *testing.T) {
	setTraceClock(t, traceTestNow)
	setWindow(t, "", "")
	pages := func(t *testing.T) [][]map[string]interface{} {
		live := liveTraceRows(t)
		return [][]map[string]interface{}{
			{live[2], traceRowLike(t, live[0], map[string]interface{}{"id": "agent-only", "squadId": "other-squad"})},
			{live[1], traceRowLike(t, live[0], map[string]interface{}{"id": "squad-only", "agent": "Hermes-ent"})},
			{live[0]},
		}
	}
	args := func(squad string) []string {
		return []string{"--agent", "Hermes", "--squad-id", squad, "--trace-id", liveTraceNewest}
	}

	stub, srv := newTracesStub(t, pages(t)...)
	stdout, _, err := runTraces(t, srv, true, args(liveTraceNewest)...)
	require.NoError(t, err)
	assert.Equal(t, []string{"0", "1", "2"}, stub.pagesRequested(t), "every page is filtered")
	assert.Equal(t, []string{liveTraceNewest}, jsonIDs(t, stdout))
	for i, q := range stub.listQueries(t) {
		assert.Equal(t, url.Values{"period": {"TWELVE_MONTHS"}, "traceId": {liveTraceNewest}}, q,
			"request %d: only the period and the id are sent", i)
	}

	_, srv = newTracesStub(t, pages(t)...)
	stdout, _, err = runTraces(t, srv, true, args("other")...)
	require.NoError(t, err)
	assert.Equal(t, "[]", strings.TrimSpace(stdout))
}
