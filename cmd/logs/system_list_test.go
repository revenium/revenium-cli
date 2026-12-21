package logs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// systemLogTestNow is the clock every System log list test runs at.
var systemLogTestNow = time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)

// liveSystemLogPageJSON is a live dev response of the System log list, four
// rows in server order (newest first), one per kind of details text. Only the
// team id and the team's name are redacted, to <team>.
const liveSystemLogPageJSON = `{
  "_embedded": {
    "systemLogResourceList": [
      {
        "_links": {
          "self": {
            "href": "/profitstream/v2/api/logs/system/internal/o43jG3n"
          }
        },
        "id": "o43jG3n",
        "resourceType": "log.system.internal",
        "label": "e0942c3e-b5d5-43d4-9f50-4a975eab4b38",
        "created": "2026-11-04T02:24:03.007Z",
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
        "status": "SUCCESS",
        "operation": "CREATE_JOB",
        "details": "Created job 'rev33-fire-20261104020538-lo2'",
        "suggestedAction": null,
        "provider": null
      },
      {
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
      },
      {
        "_links": {
          "self": {
            "href": "/profitstream/v2/api/logs/system/internal/m8BAmm2"
          }
        },
        "id": "m8BAmm2",
        "resourceType": "log.system.internal",
        "label": "a18dc789-380a-4cee-ae4f-a397dc4bcd4d",
        "created": "2026-09-15T01:54:39.976Z",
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
        "status": "WARNING",
        "operation": "AI_COMPLETION_METRIC_PROCESSING",
        "details": "AI model 'mock-model' not found in pricing catalog. Metric processed at $0 cost. Add this model to the catalog or create a tenant-specific model.",
        "suggestedAction": null,
        "provider": null
      },
      {
        "_links": {
          "self": {
            "href": "/profitstream/v2/api/logs/system/internal/eNeY1Jq"
          }
        },
        "id": "eNeY1Jq",
        "resourceType": "log.system.internal",
        "label": "6b96f620-5b65-41f7-860f-c1e960bd6b7f",
        "created": "2026-09-05T18:39:04.815Z",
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
        "operation": "LINE_ITEM_WORKFLOW_ERROR",
        "details": "No subscriber credential found for source UNCLASSIFIED and Default combination",
        "suggestedAction": "No invoice line item was created for this usage, because it could not be matched to an active subscription. AI model usage still appears in your cost reporting; tool usage that stops here does not. If you invoice customers for this usage, check the credential and its subscription for this product.",
        "provider": null
      }
    ]
  },
  "page": {
    "number": 0,
    "size": 4,
    "totalElements": 4,
    "totalPages": 1
  }
}`

// liveSystemLogEmptyJSON is the live dev answer for a window with no entries:
// a page block and no _embedded.
const liveSystemLogEmptyJSON = `{
  "page": {
    "number": 0,
    "size": 100,
    "totalElements": 0,
    "totalPages": 0
  }
}`

const systemLogListPath = "/v2/api/logs/system/internal"

// liveFailureID is the live row whose details carry a (reference: ...) value.
const liveFailureID = "NzbXNnn"

// liveSystemLogRows returns the rows of liveSystemLogPageJSON, decoded.
func liveSystemLogRows(t *testing.T) []map[string]interface{} {
	t.Helper()
	var page struct {
		Embedded struct {
			Rows []map[string]interface{} `json:"systemLogResourceList"`
		} `json:"_embedded"`
	}
	require.NoError(t, json.Unmarshal([]byte(liveSystemLogPageJSON), &page))
	require.Len(t, page.Embedded.Rows, 4)
	return page.Embedded.Rows
}

// systemLogRowLike returns a copy of base with changes applied; a nil value
// removes the key.
func systemLogRowLike(t *testing.T, base map[string]interface{}, changes map[string]interface{}) map[string]interface{} {
	t.Helper()
	row := make(map[string]interface{}, len(base))
	for k, v := range base {
		row[k] = v
	}
	for k, v := range changes {
		if v == nil {
			delete(row, k)
			continue
		}
		row[k] = v
	}
	return row
}

// systemLogRequest is one request the stub received. path is decoded.
type systemLogRequest struct {
	method, path, rawQuery string
}

// systemLogStub stands in for the System log list endpoint. It serves page N
// of pages in the live envelope, ignores every filter, and records each
// request so a test can assert what the command sent and how often.
type systemLogStub struct {
	mu       sync.Mutex
	t        *testing.T
	pages    [][]map[string]interface{}
	requests []systemLogRequest
	// failPage is the page answered with a 500, or -1 for none.
	failPage int
}

// newSystemLogStub starts a stub serving pages in order, and closes it when
// the test ends. With no rows at all it answers the live empty page.
func newSystemLogStub(t *testing.T, pages ...[]map[string]interface{}) (*systemLogStub, *httptest.Server) {
	t.Helper()
	s := &systemLogStub{t: t, pages: pages, failPage: -1}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	return s, srv
}

func (s *systemLogStub) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, systemLogRequest{method: r.Method, path: r.URL.Path, rawQuery: r.URL.RawQuery})
	if r.URL.Path != systemLogListPath {
		s.t.Errorf("system log stub: unexpected path %s", r.URL.Path)
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")

	page := 0
	if v := r.URL.Query().Get("page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			s.t.Errorf("system log stub: bad page %q", v)
		} else {
			page = n
		}
	}
	if page == s.failPage {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":"Internal Server Error","status":500}`)
		return
	}

	total := 0
	for _, p := range s.pages {
		total += len(p)
	}
	if total == 0 {
		fmt.Fprint(w, liveSystemLogEmptyJSON)
		return
	}
	rows := []map[string]interface{}{}
	if page < len(s.pages) && s.pages[page] != nil {
		rows = s.pages[page]
	}
	body, err := json.Marshal(map[string]interface{}{
		"_embedded": map[string]interface{}{"systemLogResourceList": rows},
		"page": map[string]interface{}{
			"number":        page,
			"size":          len(rows),
			"totalElements": total,
			"totalPages":    len(s.pages),
		},
	})
	if err != nil {
		s.t.Errorf("system log stub: encode response: %v", err)
		return
	}
	_, _ = w.Write(body)
}

func (s *systemLogStub) recorded() []systemLogRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]systemLogRequest(nil), s.requests...)
}

// queries returns what the command chose to send on each request: the query
// without teamId, tenantId, page and size, which the client adds itself.
func (s *systemLogStub) queries(t *testing.T) []url.Values {
	t.Helper()
	reqs := s.recorded()
	out := make([]url.Values, len(reqs))
	for i, r := range reqs {
		q, err := url.ParseQuery(r.rawQuery)
		require.NoError(t, err)
		for _, k := range []string{"teamId", "tenantId", "page", "size"} {
			q.Del(k)
		}
		out[i] = q
	}
	return out
}

// requestCount returns the number of requests the stub received.
func (s *systemLogStub) requestCount() int {
	return len(s.recorded())
}

// pagesRequested returns the page value of each request, in order.
func (s *systemLogStub) pagesRequested(t *testing.T) []string {
	t.Helper()
	reqs := s.recorded()
	out := make([]string, len(reqs))
	for i, r := range reqs {
		q, err := url.ParseQuery(r.rawQuery)
		require.NoError(t, err)
		out[i] = q.Get("page")
	}
	return out
}

// setLogClock sets the clock the window is computed from for one test, and
// restores it when the test ends.
func setLogClock(t *testing.T, now time.Time) {
	t.Helper()
	prev := nowUTC
	nowUTC = func() time.Time { return now }
	t.Cleanup(func() { nowUTC = prev })
}

// runSystemList runs `logs system list` with args against srv and returns
// what the command wrote to stdout and stderr.
func runSystemList(t *testing.T, srv *httptest.Server, jsonMode bool, args ...string) (string, string, error) {
	t.Helper()
	prevClient, prevOutput := cmd.APIClient, cmd.Output
	t.Cleanup(func() { cmd.APIClient, cmd.Output = prevClient, prevOutput })

	var out, errOut bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&out, &errOut, jsonMode, false)

	c := newSystemCmd()
	c.SilenceUsage = true
	c.SilenceErrors = true
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs(append([]string{"list"}, args...))
	err := c.Execute()
	return out.String(), errOut.String(), err
}

// sgr matches the colour codes the table renderer itself writes.
var sgr = regexp.MustCompile("\x1b\\[[0-9;]*m")

// systemLogTableRows returns the cells of each data row of a rendered System
// log table, without colour codes, keyed by the row's ID cell.
func systemLogTableRows(t *testing.T, stdout string) map[string][]string {
	t.Helper()
	rows := map[string][]string{}
	header := true
	for _, line := range strings.Split(sgr.ReplaceAllString(stdout, ""), "\n") {
		if !strings.HasPrefix(line, "│") {
			continue
		}
		parts := strings.Split(strings.Trim(line, "│"), "│")
		cells := make([]string, len(parts))
		for i, p := range parts {
			cells[i] = strings.TrimSpace(p)
		}
		require.Len(t, cells, len(systemLogTableDef.Headers), "row: %q", line)
		if header {
			header = false
			require.Equal(t, systemLogTableDef.Headers, cells, "header row")
			continue
		}
		rows[cells[0]] = cells
	}
	return rows
}

// systemLogColumn returns the index of a System log table header.
func systemLogColumn(t *testing.T, header string) int {
	t.Helper()
	for i, h := range systemLogTableDef.Headers {
		if h == header {
			return i
		}
	}
	t.Fatalf("no %q column", header)
	return -1
}

// TestSystemListTableFromLiveCapture renders the live page as a table. The
// FAILURE row's details carry no transactionId or traceId token, so both
// cells are blank; its (reference: ...) value appears only under Reference.
func TestSystemListTableFromLiveCapture(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	live := liveSystemLogRows(t)
	_, srv := newSystemLogStub(t, live)

	stdout, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)

	assert.Equal(t,
		[]string{"ID", "Created", "Operation", "Status", "Transaction ID", "Trace ID", "Reference", "Details"},
		systemLogTableDef.Headers)
	rows := systemLogTableRows(t, stdout)
	require.Len(t, rows, len(live), "every capture row appears once")
	for _, m := range live {
		assert.Contains(t, rows, str(m, "id"))
	}

	var failure map[string]interface{}
	for _, m := range live {
		if str(m, "id") == liveFailureID {
			failure = m
		}
	}
	require.NotNil(t, failure)
	details := str(failure, "details")
	open := strings.Index(details, "(reference: ")
	require.GreaterOrEqual(t, open, 0)
	wantRef := strings.TrimSuffix(details[open+len("(reference: "):], ")")

	row := rows[liveFailureID]
	require.NotNil(t, row)
	assert.Equal(t, "", row[systemLogColumn(t, "Transaction ID")])
	assert.Equal(t, "", row[systemLogColumn(t, "Trace ID")])
	assert.Equal(t, wantRef, row[systemLogColumn(t, "Reference")])
	assert.Equal(t, "AI_COMPLETION_METRIC_PROCESSING", row[systemLogColumn(t, "Operation")])
	assert.Equal(t, "FAILURE", row[systemLogColumn(t, "Status")])
	assert.Equal(t, output.FormatTimestamp(str(failure, "created")), row[systemLogColumn(t, "Created")])
	assert.Equal(t, "2026-09-18 06:49:09 UTC", row[systemLogColumn(t, "Created")])
}

// TestSystemListDefaultWindow: with neither --from nor --to, one request
// carries both bounds, the last 24 hours, and no key the API ignores.
func TestSystemListDefaultWindow(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	s, srv := newSystemLogStub(t, liveSystemLogRows(t))

	_, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)

	require.Equal(t, 1, s.requestCount())
	q := s.queries(t)[0]
	assert.Equal(t, "2026-11-08T12:00:00Z", q.Get("startDate"))
	assert.Equal(t, "2026-11-09T12:00:00Z", q.Get("endDate"))
	for _, k := range []string{"operation", "sort", "query", "status", "agent", "provider"} {
		assert.False(t, q.Has(k), "%s must not be sent", k)
	}
}

// TestSystemHelpOpensWithUndocumentedNotice: the help of `logs system` and of
// `logs system list` opens with the notice, and both carry the annotation.
func TestSystemHelpOpensWithUndocumentedNotice(t *testing.T) {
	group := newSystemCmd()
	list, _, err := group.Find([]string{"list"})
	require.NoError(t, err)
	for _, c := range []*cobra.Command{group, list} {
		assert.True(t, strings.HasPrefix(c.Long, undocumentedNotice), "%s help must open with the notice", c.Name())
		assert.Equal(t, "true", c.Annotations["undocumented"], "%s must carry the undocumented annotation", c.Name())
	}
	assert.Empty(t, Cmd.Annotations, "the logs parent reads nothing itself")
}

// TestSystemListJSON: --json prints the server's entries unchanged.
func TestSystemListJSON(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	live := liveSystemLogRows(t)
	_, srv := newSystemLogStub(t, live)

	stdout, _, err := runSystemList(t, srv, true)
	require.NoError(t, err)

	var got []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	assert.Equal(t, live, got)
	for _, m := range got {
		for _, k := range []string{"transactionId", "traceId", "reference"} {
			assert.NotContains(t, m, k)
		}
	}
}

// logWindowAccepted is every flag shape planLogWindow accepts at
// systemLogTestNow, with the bounds it must send.
var logWindowAccepted = []struct {
	name, from, to   string
	wantFrom, wantTo string
}{
	{"neither flag: the last 24 hours", "", "",
		"2026-11-08T12:00:00Z", "2026-11-09T12:00:00Z"},
	{"from alone: up to now", "2026-11-01T00:00:00Z", "",
		"2026-11-01T00:00:00Z", "2026-11-09T12:00:00Z"},
	{"to alone: the 24 hours before it", "", "2026-09-19T00:00:00Z",
		"2026-09-18T00:00:00Z", "2026-09-19T00:00:00Z"},
	{"both: as given", "2026-09-18T00:00:00Z", "2026-09-19T00:00:00Z",
		"2026-09-18T00:00:00Z", "2026-09-19T00:00:00Z"},
	{"no zone: read as UTC", "2026-09-18T00:00:00", "2026-09-19T00:00:00",
		"2026-09-18T00:00:00Z", "2026-09-19T00:00:00Z"},
	{"an offset: converted to UTC", "2026-09-18T02:00:00+02:00", "2026-09-19T00:00:00Z",
		"2026-09-18T00:00:00Z", "2026-09-19T00:00:00Z"},
	{"to in the future with a past start", "", "2026-11-10T00:00:00Z",
		"2026-11-09T00:00:00Z", "2026-11-10T00:00:00Z"},
	{"from past, to future", "2026-11-09T00:00:00Z", "2026-11-10T00:00:00Z",
		"2026-11-09T00:00:00Z", "2026-11-10T00:00:00Z"},
}

// logWindowRefusal is one window refused before any request; flag is the
// flag the message must name.
type logWindowRefusal struct {
	name, from, to, flag string
}

// logWindowRefusals are every window planLogWindow refuses at
// systemLogTestNow, each named by what it refuses.
var logWindowRefusals = []logWindowRefusal{
	{"from a date with no time", "2026-09-18", "", "--from"},
	{"from not a date-time", "yesterday", "", "--from"},
	{"to month 13", "", "2026-13-01T00:00:00Z", "--to"},
	{"from equal to to", "2026-09-18T00:00:00Z", "2026-09-18T00:00:00Z", "--from"},
	{"from after to", "2026-09-19T00:00:00Z", "2026-09-18T00:00:00Z", "--from"},
	{"from in the future with no to", "2026-11-10T00:00:00Z", "", "--from"},
	{"from and to in the same second", "2026-09-18T00:00:00.400Z", "2026-09-18T00:00:00.900Z", "--from"},
	{"both bounds in the future", "2026-12-01T00:00:00Z", "2026-12-02T00:00:00Z", "--from"},
	{"to alone a day or more ahead", "", "2026-11-11T00:00:00Z", "--to"},
	{"to alone starting exactly now", "", "2026-11-10T12:00:00Z", "--to"},
}

// TestSystemListFutureToMessage: a window that starts in the future is
// refused with a message naming the flag that set its start, and, for --to
// alone, the start the 24-hour window would have.
func TestSystemListFutureToMessage(t *testing.T) {
	cases := []struct{ name, from, to, want string }{
		{"to alone", "", "2026-11-11T00:00:00Z",
			"--to 2026-11-11T00:00:00Z alone covers the 24 hours from 2026-11-10T00:00:00Z, which is in the future"},
		{"both bounds", "2026-12-01T00:00:00Z", "2026-12-02T00:00:00Z",
			"--from 2026-12-01T00:00:00Z is in the future"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := planLogWindow(systemLogTestNow, tc.from, tc.to)
			var valErr *apierrors.ValidationError
			require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
			assert.Equal(t, tc.want, valErr.Message)
		})
	}
}

func TestPlanLogWindow(t *testing.T) {
	for _, tc := range logWindowAccepted {
		t.Run(tc.name, func(t *testing.T) {
			w, err := planLogWindow(systemLogTestNow, tc.from, tc.to)
			require.NoError(t, err)
			assert.Equal(t, tc.wantFrom, w.from.Format(time.RFC3339), "from")
			assert.Equal(t, tc.wantTo, w.to.Format(time.RFC3339), "to")
			assert.Equal(t, time.UTC, w.from.Location(), "from is UTC")
			assert.Equal(t, time.UTC, w.to.Location(), "to is UTC")
		})
	}
	for _, tc := range logWindowRefusals {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			_, err := planLogWindow(systemLogTestNow, tc.from, tc.to)
			var valErr *apierrors.ValidationError
			require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
			assert.Contains(t, valErr.Message, tc.flag)
		})
	}
}

// flagArgs returns the --from and --to arguments for a window shape.
func flagArgs(from, to string) []string {
	var args []string
	if from != "" {
		args = append(args, "--from", from)
	}
	if to != "" {
		args = append(args, "--to", to)
	}
	return args
}

// TestSystemListQueryWindow: every accepted flag shape sends one request
// whose startDate and endDate are the planned bounds, RFC 3339 UTC.
func TestSystemListQueryWindow(t *testing.T) {
	for _, tc := range logWindowAccepted {
		t.Run(tc.name, func(t *testing.T) {
			setLogClock(t, systemLogTestNow)
			s, srv := newSystemLogStub(t, liveSystemLogRows(t))
			_, _, err := runSystemList(t, srv, false, flagArgs(tc.from, tc.to)...)
			require.NoError(t, err)
			require.Equal(t, 1, s.requestCount())
			q := s.queries(t)[0]
			assert.Equal(t, []string{tc.wantFrom}, q["startDate"])
			assert.Equal(t, []string{tc.wantTo}, q["endDate"])
		})
	}
}

// TestSystemListWindowRefused: every refused window exits 4 before any
// request and prints nothing, in table and --json mode.
func TestSystemListWindowRefused(t *testing.T) {
	for _, tc := range logWindowRefusals {
		for _, jsonMode := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s json=%v", tc.name, jsonMode), func(t *testing.T) {
				setLogClock(t, systemLogTestNow)
				s, srv := newSystemLogStub(t, liveSystemLogRows(t))
				stdout, _, err := runSystemList(t, srv, jsonMode, flagArgs(tc.from, tc.to)...)
				require.Error(t, err)
				assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
				var valErr *apierrors.ValidationError
				require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
				assert.Contains(t, valErr.Message, tc.flag)
				assert.Equal(t, 0, s.requestCount(), "refused before any request")
				assert.Empty(t, stdout)
			})
		}
	}
}

// systemLogTableIDs returns the ID cell of each data row of a rendered System
// log table, in the order the rows are printed.
func systemLogTableIDs(t *testing.T, stdout string) []string {
	t.Helper()
	var ids []string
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
		ids = append(ids, strings.TrimSpace(parts[0]))
	}
	return ids
}

// systemLogJSONRows decodes --json output into its entries.
func systemLogJSONRows(t *testing.T, stdout string) []map[string]interface{} {
	t.Helper()
	var got []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
	return got
}

// systemLogJSONIDs returns the id of each entry of --json output, in order.
func systemLogJSONIDs(t *testing.T, stdout string) []string {
	t.Helper()
	got := systemLogJSONRows(t, stdout)
	ids := make([]string, len(got))
	for i, m := range got {
		ids[i] = str(m, "id")
	}
	return ids
}

// systemLogRowsWithIDs returns one row per id, each a copy of the live
// FAILURE row with that id.
func systemLogRowsWithIDs(t *testing.T, ids ...string) []map[string]interface{} {
	t.Helper()
	base := liveSystemLogRows(t)[1]
	rows := make([]map[string]interface{}, len(ids))
	for i, id := range ids {
		rows[i] = systemLogRowLike(t, base, map[string]interface{}{"id": id})
	}
	return rows
}

// TestSystemListEveryPage: with no --page, every page is fetched and every row
// of every page is printed.
func TestSystemListEveryPage(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	pages := [][]map[string]interface{}{
		systemLogRowsWithIDs(t, "p0-a", "p0-b"),
		systemLogRowsWithIDs(t, "p1-a", "p1-b"),
		systemLogRowsWithIDs(t, "p2-a"),
	}
	want := []string{"p0-a", "p0-b", "p1-a", "p1-b", "p2-a"}

	s, srv := newSystemLogStub(t, pages...)
	stdout, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"0", "1", "2"}, s.pagesRequested(t))
	assert.Equal(t, want, systemLogTableIDs(t, stdout))

	s, srv = newSystemLogStub(t, pages...)
	stdout, _, err = runSystemList(t, srv, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"0", "1", "2"}, s.pagesRequested(t))
	assert.Equal(t, want, systemLogJSONIDs(t, stdout))
}

// TestSystemListDedupe: an entry added while the pages are read pushes rows
// down one place, so page 1 repeats a row of page 0. It is printed once, with
// the cells of its first occurrence.
func TestSystemListDedupe(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	base := liveSystemLogRows(t)[1]
	a := systemLogRowLike(t, base, map[string]interface{}{"id": "A", "details": "first A (reference: ra)"})
	b0 := systemLogRowLike(t, base, map[string]interface{}{"id": "B", "details": "page zero B (reference: rb0)"})
	b1 := systemLogRowLike(t, base, map[string]interface{}{"id": "B", "details": "page one B (reference: rb1)"})
	c := systemLogRowLike(t, base, map[string]interface{}{"id": "C", "details": "first C (reference: rc)"})
	pages := [][]map[string]interface{}{{a, b0}, {b1, c}}

	_, srv := newSystemLogStub(t, pages...)
	stdout, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"A", "B", "C"}, systemLogTableIDs(t, stdout))
	rows := systemLogTableRows(t, stdout)
	require.Contains(t, rows, "B")
	assert.Equal(t, "rb0", rows["B"][systemLogColumn(t, "Reference")], "B's cells come from page 0")
	assert.Equal(t, "page zero B (reference: rb0)", rows["B"][systemLogColumn(t, "Details")])

	_, srv = newSystemLogStub(t, pages...)
	stdout, _, err = runSystemList(t, srv, true)
	require.NoError(t, err)
	got := systemLogJSONRows(t, stdout)
	require.Len(t, got, 3)
	assert.Equal(t, []string{"A", "B", "C"}, systemLogJSONIDs(t, stdout))
	assert.Equal(t, "page zero B (reference: rb0)", got[1]["details"], "B's details come from page 0")

	t.Run("rows with no id are never merged", func(t *testing.T) {
		first := systemLogRowLike(t, base, map[string]interface{}{"id": "", "details": "first"})
		second := systemLogRowLike(t, base, map[string]interface{}{"id": "", "details": "second"})
		_, srv := newSystemLogStub(t, []map[string]interface{}{first}, []map[string]interface{}{second})
		stdout, _, err := runSystemList(t, srv, true)
		require.NoError(t, err)
		got := systemLogJSONRows(t, stdout)
		require.Len(t, got, 2)
		assert.Equal(t, "first", got[0]["details"])
		assert.Equal(t, "second", got[1]["details"])
	})

	t.Run("ids are compared byte for byte", func(t *testing.T) {
		_, srv := newSystemLogStub(t, systemLogRowsWithIDs(t, "abc", "ABC", " abc", "abc"))
		stdout, _, err := runSystemList(t, srv, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"abc", "ABC", " abc"}, systemLogJSONIDs(t, stdout),
			"no case folding or trimming: only the exact repeat is dropped")
	})
}

// TestSystemListKeepsServerOrder: rows print in the order the server returned
// them, even oldest first; the command never re-sorts.
func TestSystemListKeepsServerOrder(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	base := liveSystemLogRows(t)[1]
	page := []map[string]interface{}{
		systemLogRowLike(t, base, map[string]interface{}{"id": "old", "created": "2026-09-01T00:00:00.000Z"}),
		systemLogRowLike(t, base, map[string]interface{}{"id": "mid", "created": "2026-09-02T00:00:00.000Z"}),
		systemLogRowLike(t, base, map[string]interface{}{"id": "new", "created": "2026-09-03T00:00:00.000Z"}),
	}
	want := []string{"old", "mid", "new"}

	_, srv := newSystemLogStub(t, page)
	stdout, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)
	assert.Equal(t, want, systemLogTableIDs(t, stdout))

	_, srv = newSystemLogStub(t, page)
	stdout, _, err = runSystemList(t, srv, true)
	require.NoError(t, err)
	assert.Equal(t, want, systemLogJSONIDs(t, stdout))
}

// TestSystemListFailingPage: when one page of three fails, the command exits
// with that error and prints nothing, never a list that looks complete.
func TestSystemListFailingPage(t *testing.T) {
	for _, jsonMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%v", jsonMode), func(t *testing.T) {
			setLogClock(t, systemLogTestNow)
			s, srv := newSystemLogStub(t,
				systemLogRowsWithIDs(t, "p0-a"),
				systemLogRowsWithIDs(t, "p1-a"),
				systemLogRowsWithIDs(t, "p2-a"))
			s.failPage = 1

			stdout, _, err := runSystemList(t, srv, jsonMode)
			require.Error(t, err)
			assert.Equal(t, 1, apierrors.ExitCodeFor(err))
			var apiErr *apierrors.APIError
			require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
			assert.Equal(t, http.StatusInternalServerError, apiErr.StatusCode)
			assert.Empty(t, stdout, "no partial list")
		})
	}
}

// TestSystemListReferenceNeverInTransactionColumn: on every row, the
// Transaction ID, Trace ID and Reference cells are exactly what their own
// extractor reads from details, so a reference is never shown as a
// transaction or trace id.
func TestSystemListReferenceNeverInTransactionColumn(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	live := liveSystemLogRows(t)
	planted := systemLogRowLike(t, live[1], map[string]interface{}{
		"id":      "planted",
		"details": "failed (reference: r-1) transactionId=t-1",
	})
	page := append(append([]map[string]interface{}{}, live...), planted)

	_, srv := newSystemLogStub(t, page)
	stdout, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)
	rows := systemLogTableRows(t, stdout)
	require.Len(t, rows, len(page))

	tx, trace, ref := systemLogColumn(t, "Transaction ID"), systemLogColumn(t, "Trace ID"), systemLogColumn(t, "Reference")
	for _, m := range page {
		id, details := str(m, "id"), str(m, "details")
		row := rows[id]
		require.NotNil(t, row, "row %s", id)
		assert.Equal(t, extractTransactionID(details), row[tx], "Transaction ID of %s", id)
		assert.Equal(t, extractTraceID(details), row[trace], "Trace ID of %s", id)
		assert.Equal(t, extractReference(details), row[ref], "Reference of %s", id)
		if r := extractReference(details); r != "" {
			if extractTransactionID(details) != r {
				assert.NotEqual(t, r, row[tx], "reference of %s shown as a transaction id", id)
			}
			if extractTraceID(details) != r {
				assert.NotEqual(t, r, row[trace], "reference of %s shown as a trace id", id)
			}
		}
	}

	assert.Equal(t, "t-1", rows["planted"][tx])
	assert.Equal(t, "", rows["planted"][trace])
	assert.Equal(t, "r-1", rows["planted"][ref])
	assert.Equal(t, "", rows[liveFailureID][tx])
	assert.NotEmpty(t, rows[liveFailureID][ref])
}

// TestSystemListControlCharsStripped: a server string cannot carry an escape
// sequence into the terminal, and --json keeps the server's values exactly.
func TestSystemListControlCharsStripped(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	const (
		operation = "A\x1b[31mB\x07"
		status    = "FAIL\u009bURE"
		details   = "x\x1b[2J (reference: r\x07-1)"
	)
	row := systemLogRowLike(t, liveSystemLogRows(t)[1], map[string]interface{}{
		"id": "ctl-1", "operation": operation, "status": status, "details": details,
	})

	_, srv := newSystemLogStub(t, []map[string]interface{}{row})
	stdout, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)
	// The renderer writes its own colour codes, so ESC is not asserted absent
	// from stdout: only that none follows the server's text.
	assert.NotContains(t, stdout, "A\x1b")
	assert.NotContains(t, stdout, "x\x1b")
	assert.NotContains(t, stdout, "\x07")
	assert.NotContains(t, stdout, "\u009b")
	rows := systemLogTableRows(t, stdout)
	require.Contains(t, rows, "ctl-1")
	cells := rows["ctl-1"]
	assert.Equal(t, "A[31mB", cells[systemLogColumn(t, "Operation")])
	assert.Equal(t, "FAILURE", cells[systemLogColumn(t, "Status")])
	assert.Equal(t, "r-1", cells[systemLogColumn(t, "Reference")])
	assert.Equal(t, "x[2J (reference: r-1)", cells[systemLogColumn(t, "Details")])
	for i, cell := range cells {
		assert.NotContains(t, cell, "\x1b", "column %s", systemLogTableDef.Headers[i])
		assert.NotContains(t, cell, "\x07", "column %s", systemLogTableDef.Headers[i])
		assert.NotContains(t, cell, "\u009b", "column %s", systemLogTableDef.Headers[i])
	}

	_, srv = newSystemLogStub(t, []map[string]interface{}{row})
	stdout, _, err = runSystemList(t, srv, true)
	require.NoError(t, err)
	got := systemLogJSONRows(t, stdout)
	require.Len(t, got, 1)
	assert.Equal(t, operation, got[0]["operation"], "--json keeps the server's value")
	assert.Equal(t, status, got[0]["status"])
	assert.Equal(t, details, got[0]["details"])
}

// TestSystemListDetailsTruncated: the Details cell is cut to 60 runes, the
// last an ellipsis; details that fit are shown whole; --json keeps them whole.
func TestSystemListDetailsTruncated(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	base := liveSystemLogRows(t)[1]
	long := strings.Repeat("d", 200)
	fits := strings.Repeat("e", 60)
	page := []map[string]interface{}{
		systemLogRowLike(t, base, map[string]interface{}{"id": "long", "details": long}),
		systemLogRowLike(t, base, map[string]interface{}{"id": "fits", "details": fits}),
	}

	_, srv := newSystemLogStub(t, page)
	stdout, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)
	rows := systemLogTableRows(t, stdout)
	details := systemLogColumn(t, "Details")
	require.Contains(t, rows, "long")
	require.Contains(t, rows, "fits")
	assert.Equal(t, strings.Repeat("d", 59)+"…", rows["long"][details])
	assert.Equal(t, 60, len([]rune(rows["long"][details])))
	assert.Equal(t, fits, rows["fits"][details])

	_, srv = newSystemLogStub(t, page)
	stdout, _, err = runSystemList(t, srv, true)
	require.NoError(t, err)
	got := systemLogJSONRows(t, stdout)
	require.Len(t, got, 2)
	assert.Equal(t, long, got[0]["details"], "--json keeps details whole")
	assert.Equal(t, fits, got[1]["details"])
}

// TestSystemListNullCells: a null or absent details, provider,
// suggestedAction or created prints an empty cell, never a placeholder.
func TestSystemListNullCells(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	base := liveSystemLogRows(t)[1]
	nulled := systemLogRowLike(t, base, map[string]interface{}{"id": "nulled"})
	absent := systemLogRowLike(t, base, map[string]interface{}{"id": "absent"})
	for _, k := range []string{"details", "provider", "suggestedAction", "created"} {
		nulled[k] = nil
		delete(absent, k)
	}

	_, srv := newSystemLogStub(t, []map[string]interface{}{nulled, absent})
	stdout, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)
	assert.NotContains(t, stdout, "<nil>")
	rows := systemLogTableRows(t, stdout)
	for _, id := range []string{"nulled", "absent"} {
		require.Contains(t, rows, id)
		for _, col := range []string{"Created", "Transaction ID", "Trace ID", "Reference", "Details"} {
			assert.Empty(t, rows[id][systemLogColumn(t, col)], "%s of %s", col, id)
		}
	}
}

// TestSystemListEmpty: the live empty page prints one sentence in a table and
// an empty array under --json, after one request.
func TestSystemListEmpty(t *testing.T) {
	setLogClock(t, systemLogTestNow)

	s, srv := newSystemLogStub(t)
	stdout, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)
	assert.Equal(t, 0, apierrors.ExitCodeFor(err))
	assert.Equal(t, "No System log entries found.\n", stdout)
	assert.Equal(t, 1, s.requestCount())

	s, srv = newSystemLogStub(t)
	stdout, _, err = runSystemList(t, srv, true)
	require.NoError(t, err)
	var got []interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
	assert.NotNil(t, got, "an array, not null")
	assert.Empty(t, got)
	assert.Equal(t, 1, s.requestCount())
}

// TestSystemListSingleRow: a one-row page prints a one-row table and a
// one-element array.
func TestSystemListSingleRow(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	one := []map[string]interface{}{liveSystemLogRows(t)[1]}

	_, srv := newSystemLogStub(t, one)
	stdout, _, err := runSystemList(t, srv, false)
	require.NoError(t, err)
	assert.Equal(t, []string{liveFailureID}, systemLogTableIDs(t, stdout))

	_, srv = newSystemLogStub(t, one)
	stdout, _, err = runSystemList(t, srv, true)
	require.NoError(t, err)
	assert.Equal(t, []string{liveFailureID}, systemLogJSONIDs(t, stdout))
}

// TestSystemListServerFilters: --status is sent upper-cased, --agent and
// --provider byte for byte, and every row the server returns is printed,
// because the rows carry nothing to re-check these filters against.
func TestSystemListServerFilters(t *testing.T) {
	cases := []struct {
		name, flag, value, key, want string
	}{
		{"status lower case", "--status", "failure", "status", "FAILURE"},
		{"status mixed case", "--status", "FaIlUrE", "status", "FAILURE"},
		{"agent as given", "--agent", "Hermes-ent", "agent", "Hermes-ent"},
		{"agent case kept", "--agent", "hermes", "agent", "hermes"},
		{"provider as given", "--provider", "OPENAI", "provider", "OPENAI"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setLogClock(t, systemLogTestNow)
			live := liveSystemLogRows(t)
			s, srv := newSystemLogStub(t, live)

			stdout, _, err := runSystemList(t, srv, true, tc.flag, tc.value)
			require.NoError(t, err)
			require.Equal(t, 1, s.requestCount())
			q := s.queries(t)[0]
			assert.Equal(t, []string{tc.want}, q[tc.key])
			assert.Equal(t, live, systemLogJSONRows(t, stdout), "no client-side re-check")
		})
	}
}

// TestSystemListFiltersTrimmed: surrounding spaces in a filter value are
// removed before it is sent, and --operation's exact match keeps the same
// rows for a padded value as for the plain one.
func TestSystemListFiltersTrimmed(t *testing.T) {
	cases := []struct {
		name, flag, value, key, want string
	}{
		{"status leading space", "--status", " failure", "status", "FAILURE"},
		{"agent trailing space", "--agent", "Hermes-ent ", "agent", "Hermes-ent"},
		{"provider both sides", "--provider", " OPENAI ", "provider", "OPENAI"},
		{"operation leading space", "--operation", " AI_COMPLETION_METRIC_PROCESSING", "query", "AI_COMPLETION_METRIC_PROCESSING"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setLogClock(t, systemLogTestNow)
			live := liveSystemLogRows(t)
			s, srv := newSystemLogStub(t, live)

			stdout, _, err := runSystemList(t, srv, true, tc.flag, tc.value)
			require.NoError(t, err)
			require.Equal(t, 1, s.requestCount())
			q := s.queries(t)[0]
			assert.Equal(t, []string{tc.want}, q[tc.key])

			if tc.flag != "--operation" {
				return
			}
			_, plainSrv := newSystemLogStub(t, live)
			plainOut, _, err := runSystemList(t, plainSrv, true, tc.flag, tc.want)
			require.NoError(t, err)
			plain := systemLogJSONRows(t, plainOut)
			require.NotEmpty(t, plain, "the plain value keeps at least one row")
			got := systemLogJSONRows(t, stdout)
			assert.Len(t, got, len(plain))
			assert.Equal(t, plain, got)
		})
	}
}

// systemLogP19Body is the server's answer to an unknown status, as captured
// on dev without its timestamp.
const systemLogP19Body = `{
  "status": 400,
  "error": "Bad Request",
  "message": "Invalid request",
  "path": "/profitstream/v2/api/logs/system/internal",
  "details": {
    "error": "status must be one of INFO, SUCCESS, WARNING, FAILURE, RETRY"
  }
}`

// newSystemLogStatusStub starts a stub that answers every request with
// status and body, and returns a count of the requests it received.
func newSystemLogStatusStub(t *testing.T, status int, body string) (func() int, *httptest.Server) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}, srv
}

// TestSystemListStatusRejected: a status the server does not know comes back
// as exit 4 with the server's own list of valid statuses, and nothing on
// stdout. The CLI holds no list of its own.
func TestSystemListStatusRejected(t *testing.T) {
	for _, jsonMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%v", jsonMode), func(t *testing.T) {
			setLogClock(t, systemLogTestNow)
			count, srv := newSystemLogStatusStub(t, http.StatusBadRequest, systemLogP19Body)

			stdout, _, err := runSystemList(t, srv, jsonMode, "--status", "nope")
			require.Error(t, err)
			assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
			var apiErr *apierrors.APIError
			require.True(t, errors.As(err, &apiErr), "want *APIError, got %T: %v", err, err)
			assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
			assert.Contains(t, err.Error(), "INFO, SUCCESS, WARNING, FAILURE, RETRY")
			assert.Empty(t, stdout)
			assert.Equal(t, 1, count(), "the server decides, once")
		})
	}
}

// systemLogRowsWithOperations returns one row per id and operation pair,
// each a copy of the live FAILURE row with that id and operation.
func systemLogRowsWithOperations(t *testing.T, pairs ...[2]string) []map[string]interface{} {
	t.Helper()
	base := liveSystemLogRows(t)[1]
	rows := make([]map[string]interface{}, len(pairs))
	for i, p := range pairs {
		rows[i] = systemLogRowLike(t, base, map[string]interface{}{"id": p[0], "operation": p[1]})
	}
	return rows
}

// TestSystemListOperationExact: --operation is sent as query, never as
// operation, and only rows whose operation equals it, ignoring case, are
// printed, in server order. The stub ignores query and returns rows a
// substring search would also return, so the exactness is the CLI's own.
func TestSystemListOperationExact(t *testing.T) {
	page := systemLogRowsWithOperations(t,
		[2]string{"cj-1", "CREATE_JOB"},
		[2]string{"bd-1", "BULK_DELETE_JOBS"},
		[2]string{"ai-1", "AI_COMPLETION_METRIC_PROCESSING"},
		[2]string{"cj-2", "CREATE_JOB"},
	)
	want := []string{"cj-1", "cj-2"}

	for _, jsonMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%v", jsonMode), func(t *testing.T) {
			setLogClock(t, systemLogTestNow)
			s, srv := newSystemLogStub(t, page)

			stdout, _, err := runSystemList(t, srv, jsonMode, "--operation", "create_job")
			require.NoError(t, err)
			require.Equal(t, 1, s.requestCount())
			q := s.queries(t)[0]
			assert.Equal(t, []string{"create_job"}, q["query"])
			assert.False(t, q.Has("operation"), "the API has no operation parameter")
			if jsonMode {
				assert.Equal(t, want, systemLogJSONIDs(t, stdout))
			} else {
				assert.Equal(t, want, systemLogTableIDs(t, stdout))
			}
		})
	}
}

// TestSystemListOperationFetchesEveryPage: with --operation, every page is
// fetched even when --page and --page-size are given, so a match on a later
// page is not hidden by the page boundary.
func TestSystemListOperationFetchesEveryPage(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	pages := [][]map[string]interface{}{
		systemLogRowsWithOperations(t, [2]string{"p0", "BULK_DELETE_JOBS"}),
		systemLogRowsWithOperations(t, [2]string{"p1", "AI_COMPLETION_METRIC_PROCESSING"}),
		systemLogRowsWithOperations(t, [2]string{"p2", "CREATE_JOB"}),
	}

	s, srv := newSystemLogStub(t, pages...)
	stdout, _, err := runSystemList(t, srv, true, "--operation", "CREATE_JOB", "--page", "0", "--page-size", "1")
	require.NoError(t, err)
	assert.Equal(t, []string{"0", "1", "2"}, s.pagesRequested(t))
	assert.Equal(t, []string{"p2"}, systemLogJSONIDs(t, stdout))
}

// TestSystemListOperationNoMatch: an --operation no row has prints the empty
// state and exits 0.
func TestSystemListOperationNoMatch(t *testing.T) {
	page := systemLogRowsWithOperations(t,
		[2]string{"cj-1", "CREATE_JOB"},
		[2]string{"ai-1", "AI_COMPLETION_METRIC_PROCESSING"},
	)
	setLogClock(t, systemLogTestNow)

	_, srv := newSystemLogStub(t, page)
	stdout, _, err := runSystemList(t, srv, false, "--operation", "NOPE")
	require.NoError(t, err)
	assert.Equal(t, 0, apierrors.ExitCodeFor(err))
	assert.Equal(t, "No System log entries found.\n", stdout)

	_, srv = newSystemLogStub(t, page)
	stdout, _, err = runSystemList(t, srv, true, "--operation", "NOPE")
	require.NoError(t, err)
	var got []interface{}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout: %s", stdout)
	assert.NotNil(t, got, "an array, not null")
	assert.Empty(t, got)
}

// TestSystemListBlankRefused: a blank or whitespace-only filter value exits 4
// naming the flag, before any request, and prints nothing.
func TestSystemListBlankRefused(t *testing.T) {
	for _, flag := range []string{"status", "operation", "agent", "provider"} {
		for _, value := range []string{"", "   "} {
			for _, jsonMode := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s=%q json=%v", flag, value, jsonMode), func(t *testing.T) {
					setLogClock(t, systemLogTestNow)
					s, srv := newSystemLogStub(t, liveSystemLogRows(t))

					stdout, _, err := runSystemList(t, srv, jsonMode, "--"+flag, value)
					require.Error(t, err)
					assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
					var valErr *apierrors.ValidationError
					require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T: %v", err, err)
					assert.Contains(t, valErr.Message, "--"+flag)
					assert.Equal(t, 0, s.requestCount(), "refused before any request")
					assert.Empty(t, stdout)
				})
			}
		}
	}
}

// TestSystemListQuery: with every flag given, the one request carries exactly
// the window and the four filters, each the way the server reads it, and
// never operation or sort.
func TestSystemListQuery(t *testing.T) {
	setLogClock(t, systemLogTestNow)
	s, srv := newSystemLogStub(t, liveSystemLogRows(t))

	_, _, err := runSystemList(t, srv, false,
		"--from", "2026-09-18T00:00:00Z", "--to", "2026-09-19T00:00:00Z",
		"--status", "failure", "--operation", "AI_COMPLETION_METRIC_PROCESSING",
		"--agent", "Hermes-ent", "--provider", "OPENAI")
	require.NoError(t, err)
	require.Equal(t, 1, s.requestCount())

	q := s.queries(t)[0]
	assert.Equal(t, url.Values{
		"startDate": {"2026-09-18T00:00:00Z"},
		"endDate":   {"2026-09-19T00:00:00Z"},
		"status":    {"FAILURE"},
		"query":     {"AI_COMPLETION_METRIC_PROCESSING"},
		"agent":     {"Hermes-ent"},
		"provider":  {"OPENAI"},
	}, q)
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	assert.Equal(t, []string{"agent", "endDate", "provider", "query", "startDate", "status"}, keys)
	assert.False(t, q.Has("operation"), "the API has no operation parameter")
	assert.False(t, q.Has("sort"), "the API ignores sort")
}

// TestSystemListHelpNamesSides: each filter's help says which side applies
// it: --status is upper-cased for the server, --operation is made exact on
// the client, --agent is the server's alone, and --provider is unconfirmed.
func TestSystemListHelpNamesSides(t *testing.T) {
	group := newSystemCmd()
	list, _, err := group.Find([]string{"list"})
	require.NoError(t, err)

	want := map[string][]string{
		"status":    {"upper-cased"},
		"operation": {"exact", "client"},
		"agent":     {"server", "do not show their agent"},
		"provider":  {"not yet confirmed"},
	}
	for flag, phrases := range want {
		f := list.Flags().Lookup(flag)
		require.NotNil(t, f, "--%s is defined", flag)
		usage := strings.ToLower(f.Usage)
		for _, p := range phrases {
			assert.Contains(t, usage, p, "--%s help", flag)
		}
	}
}
