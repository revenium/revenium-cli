package squads

import (
	"bytes"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	rerrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// fixtureSquadExecutionsFlat is a real-schema EntityModelSquadExecutionResource_Read
// array fixture (RESEARCH: id, squadName, agentCount, traceCount, duration,
// totalCost, status) backing the flat GET /v2/api/squads endpoint.
const fixtureSquadExecutionsFlat = `[
	{
		"id": "squad-loan-proc-12345",
		"resourceType": "squadExecution",
		"label": "Loan Processing",
		"squadName": "Loan Processing",
		"startTime": "2025-09-01T00:00:00Z",
		"endTime": "2025-09-01T00:01:30Z",
		"duration": 90000,
		"agentCount": 5,
		"traceCount": 3,
		"totalCost": 0.0524,
		"status": "SUCCESS"
	}
]`

// fixtureSquadExecutionsGroup backs the within-group endpoint
// (GET /v2/api/squads/entities/{groupId}/executions). The live response is a
// Spring HATEOAS envelope, items under _embedded.squadExecutionResourceList
// plus a page block, not a plain array; this fixture follows that captured
// shape.
const fixtureSquadExecutionsGroup = `{
	"_embedded": {
		"squadExecutionResourceList": [
			{
				"id": "squad-loan-proc-67890",
				"resourceType": "squadExecution",
				"label": "Loan Processing 2",
				"squadName": "Loan Processing 2",
				"startTime": "2025-09-02T00:00:00Z",
				"endTime": "2025-09-02T00:01:30Z",
				"duration": 45000,
				"agentCount": 2,
				"traceCount": 1,
				"totalCost": 0.0111,
				"status": "SUCCESS",
				"created": "2025-09-02T00:00:00Z",
				"updated": "2025-09-02T00:01:30Z",
				"_links": {"self": {"href": "/v2/api/squads/squad-loan-proc-67890"}}
			}
		]
	},
	"page": {"size": 100, "totalElements": 1, "totalPages": 1, "number": 0}
}`

// pagedSquadExecutions returns one page of the group endpoint's HATEOAS
// envelope, with items under _embedded.squadExecutionResourceList. _embedded
// is omitted when there are no items, as Spring does.
func pagedSquadExecutions(page, totalPages int, items ...map[string]interface{}) string {
	env := map[string]interface{}{
		"page": map[string]interface{}{
			"size":          100,
			"totalElements": len(items),
			"totalPages":    totalPages,
			"number":        page,
		},
	}
	if len(items) > 0 {
		list := make([]interface{}, len(items))
		for i, it := range items {
			list[i] = it
		}
		env["_embedded"] = map[string]interface{}{"squadExecutionResourceList": list}
	}
	b, err := json.Marshal(env)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// squadExecutionItem hand-builds (D-27-12) one group-endpoint item carrying
// the live key set: id, resourceType, label, squadName, startTime, endTime,
// duration, agentCount, traceCount, totalCost, status, created, updated and
// _links.
func squadExecutionItem(id string) map[string]interface{} {
	return map[string]interface{}{
		"id":           id,
		"resourceType": "squadExecution",
		"label":        "Group run " + id,
		"squadName":    "Hermes-test",
		"startTime":    "2026-10-01T00:00:00Z",
		"endTime":      "2026-10-01T00:01:00Z",
		"duration":     60000,
		"agentCount":   2,
		"traceCount":   3,
		"totalCost":    0.0123,
		"status":       "SUCCESS",
		"created":      "2026-10-01T00:00:00Z",
		"updated":      "2026-10-01T00:01:00Z",
		"_links": map[string]interface{}{
			"self": map[string]interface{}{"href": "/v2/api/squads/" + id},
		},
	}
}

func TestSquadsExecutionsFlatNoArg(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, fixtureSquadExecutionsFlat)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)
	periodFlag = ""

	c := newExecutionsCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{})
	err := c.Execute()

	require.NoError(t, err)
	assert.Equal(t, "/v2/api/squads", gotPath)
	assert.Contains(t, buf.String(), "Loan Processing")
}

func TestSquadsExecutionsRejectsPathTraversal(t *testing.T) {
	requestCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, fixtureSquadExecutionsGroup)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)
	periodFlag = ""

	c := newExecutionsCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"../evil"})
	err := c.Execute()

	require.Error(t, err)
	assert.Equal(t, 0, requestCount, "path traversal must be rejected before any HTTP request")
}

func TestSquadsExecutionsRejectsTwoArgs(t *testing.T) {
	requestCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, fixtureSquadExecutionsGroup)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)
	periodFlag = ""

	c := newExecutionsCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"group-a", "group-b"})
	err := c.Execute()

	require.Error(t, err)
	assert.Equal(t, 0, requestCount, "MaximumNArgs(1) must reject two args before any HTTP request")
}

func TestSquadsExecutionsFlatDelegatesToSharedHelper(t *testing.T) {
	// Proves the flat (no-arg) branch shares the exact fetch path with
	// `metrics squads` (D-04) by asserting it produces the same request
	// shape cmd.FetchSquadExecutions issues (path + no group segment).
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, fixtureSquadExecutionsFlat)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)
	periodFlag = ""

	c := newExecutionsCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{})
	err := c.Execute()

	require.NoError(t, err)
	assert.Equal(t, "/v2/api/squads", gotPath, "flat branch must hit the same path as cmd.FetchSquadExecutions")
}

func TestSquadsExecutionsEmptyFlat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, "[]")
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)
	periodFlag = ""

	c := newExecutionsCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{})
	err := c.Execute()

	require.NoError(t, err)
	assert.Contains(t, buf.String(), "No executions found.")
}

// groupRequest is one request recorded by the group-branch stub.
type groupRequest struct {
	escapedPath string
	page        string
	size        string
	period      string
	hasPeriod   bool
}

// groupStub records every request under a mutex and answers from respond.
type groupStub struct {
	mu   sync.Mutex
	reqs []groupRequest
}

func (g *groupStub) handler(respond func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		_, hasPeriod := q["period"]
		g.mu.Lock()
		g.reqs = append(g.reqs, groupRequest{
			escapedPath: r.URL.EscapedPath(),
			page:        q.Get("page"),
			size:        q.Get("size"),
			period:      q.Get("period"),
			hasPeriod:   hasPeriod,
		})
		g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		respond(w, r)
	}
}

func (g *groupStub) requests() []groupRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]groupRequest(nil), g.reqs...)
}

// TestSquadsExecutionsWithinGroupFetchesEveryPage proves the group branch
// fetches every page the server reports, in table and --json mode alike, keeps
// every row exactly once across the page boundary and renders rows in server
// order (page 0's before page 1's).
func TestSquadsExecutionsWithinGroupFetchesEveryPage(t *testing.T) {
	for _, mode := range []string{"json", "table"} {
		t.Run(mode, func(t *testing.T) {
			stub := &groupStub{}
			srv := httptest.NewServer(stub.handler(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("page") {
				case "0":
					fmt.Fprint(w, pagedSquadExecutions(0, 2, squadExecutionItem("exec-1"), squadExecutionItem("exec-2")))
				case "1":
					fmt.Fprint(w, pagedSquadExecutions(1, 2, squadExecutionItem("exec-3")))
				default:
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, `{"status":400,"message":"unexpected page"}`)
				}
			}))
			defer srv.Close()

			var buf bytes.Buffer
			cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
			cmd.Output = output.NewWithWriter(&buf, &buf, mode == "json", false)
			periodFlag = "NINETY_DAYS"
			t.Cleanup(func() { periodFlag = "" })

			c := newExecutionsCmd()
			c.SetOut(&buf)
			c.SetArgs([]string{"JMwX9g4"})
			require.NoError(t, c.Execute())

			reqs := stub.requests()
			require.Len(t, reqs, 2, "both pages must be fetched, and nothing more")
			for i, r := range reqs {
				assert.Equal(t, "/v2/api/squads/entities/JMwX9g4/executions", r.escapedPath)
				assert.Equal(t, "NINETY_DAYS", r.period)
				assert.Equal(t, "100", r.size)
				assert.Equal(t, fmt.Sprint(i), r.page)
			}

			out := buf.String()
			if mode == "json" {
				var rows []map[string]interface{}
				require.NoError(t, json.Unmarshal([]byte(out), &rows), out)
				require.Len(t, rows, 3, "--json must hold both pages' rows")
				assert.Equal(t, "exec-1", rows[0]["id"])
				assert.Equal(t, "exec-2", rows[1]["id"])
				assert.Equal(t, "exec-3", rows[2]["id"])
				return
			}
			for _, id := range []string{"exec-1", "exec-2", "exec-3"} {
				assert.Equal(t, 1, strings.Count(out, id), "row %s must appear exactly once", id)
			}
			assert.Less(t, strings.Index(out, "exec-2"), strings.Index(out, "exec-3"),
				"page 0's rows render before page 1's")
		})
	}
}

// TestSquadsExecutionsHelpTextDescribesGroupBranch pins that --help and
// Example describe both branches as they are, say where the group id comes
// from, and describe no hold.
func TestSquadsExecutionsHelpTextDescribesGroupBranch(t *testing.T) {
	c := newExecutionsCmd()
	assert.Contains(t, c.Long, "flat", "help text must explain the no-arg flat branch")
	assert.Contains(t, c.Long, "group", "help text must explain the with-arg group branch")
	assert.Contains(t, c.Long, `ID column of "revenium squads list"`, "help text must say where the group id comes from")
	assert.Contains(t, c.Long, "--period", "help text must say to pass the same --period to both commands")

	all := c.Long + "\n" + c.Example
	for _, banned := range []string{"D-12", "HELD", "held", "unconfirmed", "identity space"} {
		assert.NotContains(t, all, banned, "help and Example must not describe a hold")
	}

	assert.Contains(t, c.Example, "revenium squads list --period NINETY_DAYS")
	assert.Contains(t, c.Example, "revenium squads executions JMwX9g4 --period NINETY_DAYS")
}

// runGroup runs `squads executions <arg>` against a stub answering with
// respond, and returns the command's error, its combined output and the
// requests the stub recorded.
func runGroup(t *testing.T, arg string, jsonMode bool, respond func(w http.ResponseWriter, r *http.Request)) (error, string, []groupRequest) {
	t.Helper()
	stub := &groupStub{}
	srv := httptest.NewServer(stub.handler(respond))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, jsonMode, false)
	periodFlag = ""

	c := newExecutionsCmd()
	c.SetOut(&buf)
	c.SetErr(&bytes.Buffer{})
	c.SetArgs([]string{arg})
	err := c.Execute()
	return err, buf.String(), stub.requests()
}

// TestSquadsExecutionsGroupBadRequestHint proves a 400 on the group branch
// keeps the server's message first and adds where squad group IDs come from,
// with the status and body unchanged (exit 4 follows from the status), while a
// 404 or 500 passes through without the hint.
func TestSquadsExecutionsGroupBadRequestHint(t *testing.T) {
	t.Run("400", func(t *testing.T) {
		body := `{"status":400,"message":"Couldn't decode: zzzzzz"}`
		err, _, reqs := runGroup(t, "zzzzzz", false, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, body)
		})
		require.Error(t, err)
		require.Len(t, reqs, 1)

		assert.True(t, strings.HasPrefix(err.Error(), "Request failed (HTTP 400): Couldn't decode: zzzzzz"),
			"the server's message comes first: %q", err.Error())
		assert.Contains(t, err.Error(), "ID column of 'revenium squads list'")

		var apiErr *rerrors.APIError
		require.True(t, stderrors.As(err, &apiErr), "the hinted error must still carry an *APIError")
		assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
		assert.Equal(t, body, apiErr.Body)
		assert.Equal(t, 4, rerrors.ExitCodeFor(err))
	})

	for _, tc := range []struct {
		name   string
		status int
	}{
		{"500", http.StatusInternalServerError},
		{"404", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err, _, reqs := runGroup(t, "JMwX9g4", false, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, `{"status":0,"message":"boom"}`)
			})
			require.Error(t, err)
			require.NotEmpty(t, reqs)
			assert.NotContains(t, err.Error(), "ID column")

			var apiErr *rerrors.APIError
			require.True(t, stderrors.As(err, &apiErr))
			assert.Equal(t, tc.status, apiErr.StatusCode)
		})
	}
}

// TestSquadsExecutionsGroupBadRequestHintBothModes pins that a 400 on the
// group branch yields the same hinted error in table and --json mode: the
// error reporter renders err.Error() in both, so the server's message, the
// hint and exit 4 must not depend on the output mode.
func TestSquadsExecutionsGroupBadRequestHintBothModes(t *testing.T) {
	badRequest := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"status":400,"message":"Couldn't decode: zzzzzz"}`)
	}

	tableErr, _, _ := runGroup(t, "zzzzzz", false, badRequest)
	jsonErr, _, _ := runGroup(t, "zzzzzz", true, badRequest)
	require.Error(t, tableErr)
	require.Error(t, jsonErr)

	assert.Equal(t, tableErr.Error(), jsonErr.Error(), "the hinted text must not depend on the output mode")
	for name, err := range map[string]error{"table": tableErr, "json": jsonErr} {
		assert.True(t, strings.HasPrefix(err.Error(), "Request failed (HTTP 400): Couldn't decode: zzzzzz"),
			"%s mode: the server's message comes first: %q", name, err.Error())
		assert.Contains(t, err.Error(), "ID column of 'revenium squads list'", "%s mode: the hint is present", name)
		assert.Equal(t, 4, rerrors.ExitCodeFor(err), "%s mode: exit code", name)
	}
}

// TestWithGroupIDHintWrapsTheSameAPIError pins that the 400 hint wraps the
// error it was given instead of rebuilding it: the original *APIError pointer
// is what errors.As finds, so every field it carries (and any field added to
// it later) survives, and any wrapping around it is kept. Every other error is
// returned as the identical value.
func TestWithGroupIDHintWrapsTheSameAPIError(t *testing.T) {
	t.Run("400 wraps the same value", func(t *testing.T) {
		orig := &rerrors.APIError{StatusCode: http.StatusBadRequest, Message: "m", Body: "b"}
		got := withGroupIDHint(orig)

		var apiErr *rerrors.APIError
		require.True(t, stderrors.As(got, &apiErr), "the hinted error must still carry an *APIError")
		assert.Same(t, orig, apiErr, "errors.As must find the original pointer, not a copy")
		assert.True(t, stderrors.Is(got, orig), "errors.Is must match the original error")
		assert.Equal(t, orig.Error()+"\n\n"+groupIDHint, got.Error())
	})

	t.Run("an earlier wrap survives", func(t *testing.T) {
		orig := &rerrors.APIError{StatusCode: http.StatusBadRequest, Message: "m", Body: "b"}
		got := withGroupIDHint(fmt.Errorf("ctx: %w", orig))

		assert.True(t, strings.HasPrefix(got.Error(), "ctx: "), "an outer wrap's prefix must survive: %q", got.Error())
		assert.Contains(t, got.Error(), groupIDHint)
		var apiErr *rerrors.APIError
		require.True(t, stderrors.As(got, &apiErr))
		assert.Same(t, orig, apiErr)
	})

	t.Run("404 passes through", func(t *testing.T) {
		orig := &rerrors.APIError{StatusCode: http.StatusNotFound, Message: "m"}
		got := withGroupIDHint(orig)
		assert.Same(t, orig, got)
	})

	t.Run("500 passes through", func(t *testing.T) {
		orig := &rerrors.APIError{StatusCode: http.StatusInternalServerError, Message: "m"}
		got := withGroupIDHint(orig)
		assert.Same(t, orig, got)
	})

	t.Run("non-API error passes through", func(t *testing.T) {
		orig := stderrors.New("boom")
		assert.Equal(t, orig, withGroupIDHint(orig))
		assert.True(t, orig == withGroupIDHint(orig), "a non-API error must be the identical value")
	})
}

// TestSquadsExecutionsGroupEmpty proves a group with no executions in the
// window is an honest empty: `No executions found.` in a table and exactly
// `[]` under --json, after one request.
func TestSquadsExecutionsGroupEmpty(t *testing.T) {
	empty := func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, pagedSquadExecutions(0, 0))
	}
	t.Run("table", func(t *testing.T) {
		err, out, reqs := runGroup(t, "JMwX9g4", false, empty)
		require.NoError(t, err)
		assert.Len(t, reqs, 1)
		assert.Contains(t, out, "No executions found.")
	})
	t.Run("json", func(t *testing.T) {
		err, out, reqs := runGroup(t, "JMwX9g4", true, empty)
		require.NoError(t, err)
		assert.Len(t, reqs, 1)
		assert.Equal(t, "[]", strings.TrimSpace(out))
	})
}

// TestSquadsExecutionsGroupEscapesID proves the group id travels byte for
// byte as one escaped path segment, with its case kept, and that an empty id
// is refused before any request.
func TestSquadsExecutionsGroupEscapesID(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, pagedSquadExecutions(0, 1, squadExecutionItem("exec-1")))
	}
	for _, tc := range []struct {
		arg  string
		want string
	}{
		{"a/b", "/v2/api/squads/entities/a%2Fb/executions"},
		{"a b", "/v2/api/squads/entities/a%20b/executions"},
		{"JMwX9g4", "/v2/api/squads/entities/JMwX9g4/executions"},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			err, _, reqs := runGroup(t, tc.arg, false, ok)
			require.NoError(t, err)
			require.Len(t, reqs, 1)
			assert.Equal(t, tc.want, reqs[0].escapedPath)
			assert.False(t, reqs[0].hasPeriod, "no --period means no period parameter")
		})
	}

	t.Run("empty arg", func(t *testing.T) {
		err, _, reqs := runGroup(t, "", false, ok)
		require.Error(t, err)
		assert.Empty(t, reqs, "an empty id must be refused before any request")
	})
}
