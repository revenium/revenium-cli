package models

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

func TestListModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/api/sources/ai/models", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[
			{"id": "mdl-1", "created": "2024-01-15T10:00:00Z", "name": "GPT-4", "provider": "OpenAI", "mode": "chat"},
			{"id": "mdl-2", "name": "Claude", "provider": "Anthropic", "mode": "completion"}
		]`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newListCmd()
	c.SetOut(&buf)
	err := c.Execute()

	require.NoError(t, err)
	out := buf.String()
	assert.Contains(t, out, "mdl-1")
	assert.Contains(t, out, "GPT-4")
	assert.Contains(t, out, "OpenAI")
	assert.Contains(t, out, "chat")
	assert.Contains(t, out, "mdl-2")
	assert.Contains(t, out, "Claude")
	assert.Contains(t, out, "Anthropic")
	assert.Contains(t, out, "Created")
	assert.Contains(t, out, "2024-01-15 10:00:00 UTC")
}

func TestListModelsEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newListCmd()
	c.SetOut(&buf)
	err := c.Execute()

	require.NoError(t, err)
	assert.Contains(t, buf.String(), "No models found.")
}

func TestListModelsJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[
			{"id": "mdl-1", "name": "GPT-4", "provider": "OpenAI", "mode": "chat"}
		]`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, true, false)

	c := newListCmd()
	c.SetOut(&buf)
	err := c.Execute()

	require.NoError(t, err)
	var result []map[string]interface{}
	err = json.Unmarshal(buf.Bytes(), &result)
	require.NoError(t, err)
	assert.Len(t, result, 1)
	assert.Equal(t, "mdl-1", result[0]["id"])
}

func TestListModelsEmptyJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, true, false)

	c := newListCmd()
	c.SetOut(&buf)
	err := c.Execute()

	require.NoError(t, err)
	var result []interface{}
	err = json.Unmarshal(buf.Bytes(), &result)
	require.NoError(t, err)
	assert.Empty(t, result)
}

// runModelsList runs `models list` against the stub server with the given
// arguments and returns what it wrote to stdout.
func runModelsList(t *testing.T, srvURL string, jsonMode bool, args ...string) (string, error) {
	t.Helper()
	prevClient, prevOutput := cmd.APIClient, cmd.Output
	t.Cleanup(func() { cmd.APIClient, cmd.Output = prevClient, prevOutput })

	var stdout, stderr bytes.Buffer
	cmd.APIClient = api.NewClient(srvURL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&stdout, &stderr, jsonMode, false)

	c := newListCmd()
	c.SilenceUsage = true
	c.SilenceErrors = true
	c.SetOut(&stdout)
	c.SetErr(&stderr)
	c.SetArgs(args)
	err := c.Execute()
	return stdout.String(), err
}

// listedIDs decodes a JSON array of models and returns their ids in order.
func listedIDs(t *testing.T, out string) []string {
	t.Helper()
	var rows []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(out), &rows), "stdout must be a JSON array: %q", out)
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i], _ = row["id"].(string)
	}
	return ids
}

// onlyCatalogRequest asserts the stub saw exactly one request and returns its
// parsed URL.
func onlyCatalogRequest(t *testing.T, s *catalogStub) *url.URL {
	t.Helper()
	reqs := s.requests()
	require.Len(t, reqs, 1, "expected exactly one request, got %+v", reqs)
	u, err := url.Parse(reqs[0].path + "?" + reqs[0].rawQuery)
	require.NoError(t, err)
	return u
}

// tableIDs returns the ID column of the one table drawn in out, header
// excluded, in the order the rows were drawn.
func tableIDs(out string) []string {
	rows := fieldsTableRows(out)
	ids := []string{}
	for i, row := range rows {
		if i == 0 || len(row) == 0 {
			continue
		}
		ids = append(ids, row[0])
	}
	return ids
}

func TestListModelsSearch(t *testing.T) {
	s, srv := newCatalogStub(t)

	out, err := runModelsList(t, srv.URL, true, "--search", "gpt-4o")
	require.NoError(t, err)
	u := onlyCatalogRequest(t, s)
	assert.Equal(t, url.Values{"query": {"gpt-4o"}}, catalogQuery(u), "a substring search sends query and never exactMatch")
	assert.Equal(t, []string{"mdl-g1", "mdl-g2", "mdl-o1", "mdl-o2"}, listedIDs(t, out))

	s2, srv2 := newCatalogStub(t)
	out, err = runModelsList(t, srv2.URL, false, "--search", "gpt-4o")
	require.NoError(t, err)
	onlyCatalogRequest(t, s2)
	assert.Equal(t, []string{"mdl-g1", "mdl-g2", "mdl-o1", "mdl-o2"}, tableIDs(out), "table output: %q", out)
}

func TestListModelsProvider(t *testing.T) {
	s, srv := newCatalogStub(t)
	out, err := runModelsList(t, srv.URL, true, "--provider", "openrouter")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"provider": {"openrouter"}}, catalogQuery(onlyCatalogRequest(t, s)))
	assert.Equal(t, []string{"mdl-t1"}, listedIDs(t, out))

	s, srv = newCatalogStub(t)
	out, err = runModelsList(t, srv.URL, true, "--provider", "OPENROUTER")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"provider": {"OPENROUTER"}}, catalogQuery(onlyCatalogRequest(t, s)), "the provider is sent exactly as typed")
	ids := listedIDs(t, out)
	assert.Equal(t, []string{"mdl-o1", "mdl-o2", "mdl-c1", "mdl-c2", "mdl-x1", "mdl-m1"}, ids)
	assert.NotContains(t, ids, "mdl-t1")
}

func TestListModelsSearchAndProvider(t *testing.T) {
	s, srv := newCatalogStub(t)
	out, err := runModelsList(t, srv.URL, true, "--search", "jev", "--provider", "openrouter")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"query": {"jev"}, "provider": {"openrouter"}}, catalogQuery(onlyCatalogRequest(t, s)))
	assert.Equal(t, []string{"mdl-t1"}, listedIDs(t, out))
}

func TestListModelsWithPage(t *testing.T) {
	s, srv := newCatalogStub(t)
	out, err := runModelsList(t, srv.URL, true, "--search", "gpt", "--page", "0", "--page-size", "2")
	require.NoError(t, err)
	q := onlyCatalogRequest(t, s).Query()
	assert.Equal(t, []string{"gpt"}, q["query"])
	assert.Equal(t, []string{"0"}, q["page"])
	assert.Equal(t, []string{"2"}, q["size"])
	assert.Equal(t, []string{"mdl-g1", "mdl-g2"}, listedIDs(t, out))
}

func TestListModelsNoFilterParams(t *testing.T) {
	s, srv := newCatalogStub(t)
	out, err := runModelsList(t, srv.URL, true)
	require.NoError(t, err)
	assert.Empty(t, catalogQuery(onlyCatalogRequest(t, s)), "with no flags no filter key is sent")
	assert.Len(t, listedIDs(t, out), 10)
}

func TestListModelsBlankRefused(t *testing.T) {
	for _, tc := range []struct{ flag, value string }{
		{"search", ""},
		{"provider", " "},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			s, srv := newCatalogStub(t)
			out, err := runModelsList(t, srv.URL, true, "--"+tc.flag, tc.value)
			require.Error(t, err)
			assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
			var valErr *apierrors.ValidationError
			require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T", err)
			assert.Contains(t, valErr.Message, "--"+tc.flag)
			assert.Empty(t, s.requests(), "a blank filter must be refused before any request")
			assert.Empty(t, out)
		})
	}
}

func TestListModelsSearchNoMatch(t *testing.T) {
	_, srv := newCatalogStub(t)
	out, err := runModelsList(t, srv.URL, false, "--search", "zzz-none")
	require.NoError(t, err)
	assert.Equal(t, "No models found.", strings.TrimSpace(out))

	_, srv = newCatalogStub(t)
	out, err = runModelsList(t, srv.URL, true, "--search", "zzz-none")
	require.NoError(t, err)
	assert.Equal(t, "[]", strings.TrimSpace(out))
}

func TestListModelsQueryEncoding(t *testing.T) {
	for _, search := range []string{"claude-3-5-sonnet@20240620", "meta/llama:free", "a+b c&d"} {
		t.Run(search, func(t *testing.T) {
			s, srv := newCatalogStub(t)
			_, err := runModelsList(t, srv.URL, true, "--search", search)
			require.NoError(t, err)
			reqs := s.requests()
			require.Len(t, reqs, 1)
			parsed, err := url.ParseQuery(reqs[0].rawQuery)
			require.NoError(t, err)
			assert.Equal(t, []string{search}, parsed["query"], "the search must arrive byte for byte as one value")
			if search == "meta/llama:free" {
				assert.Contains(t, reqs[0].rawQuery, "query=meta%2Fllama%3Afree")
			}
		})
	}
}

func TestListModelsKeepsServerOrder(t *testing.T) {
	s, srv := newCatalogStub(t)
	for i, j := 0, len(s.rows)-1; i < j; i, j = i+1, j-1 {
		s.rows[i], s.rows[j] = s.rows[j], s.rows[i]
	}
	want := make([]string, 0, len(s.rows))
	for _, row := range s.rows {
		want = append(want, row["id"].(string))
	}
	require.Equal(t, "mdl-m1", want[0])

	out, err := runModelsList(t, srv.URL, true)
	require.NoError(t, err)
	assert.Equal(t, want, listedIDs(t, out), "rows render in the order the server returned them")

	out, err = runModelsList(t, srv.URL, false)
	require.NoError(t, err)
	assert.Equal(t, want, tableIDs(out))
}
