package sources

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListSources(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/api/sources", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[
			{"id": "src-1", "created": "2024-01-15T10:00:00Z", "name": "My API", "type": "API", "status": "active"},
			{"id": "src-2", "name": "AI Service", "type": "AI", "status": "inactive"}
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
	assert.Contains(t, out, "src-1")
	assert.Contains(t, out, "My API")
	assert.Contains(t, out, "API")
	assert.Contains(t, out, "active")
	assert.Contains(t, out, "src-2")
	assert.Contains(t, out, "AI Service")
	assert.Contains(t, out, "Created")
	assert.Contains(t, out, "2024-01-15 10:00:00 UTC")
}

func TestListSourcesEmpty(t *testing.T) {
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
	assert.Contains(t, buf.String(), "No sources found.")
}

func TestListSourcesJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[
			{"id": "src-1", "name": "My API", "type": "API", "status": "active"}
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
	// Verify output is valid JSON array
	var result []map[string]interface{}
	err = json.Unmarshal(buf.Bytes(), &result)
	require.NoError(t, err)
	assert.Len(t, result, 1)
	assert.Equal(t, "src-1", result[0]["id"])
}

func TestListSourcesEmptyJSON(t *testing.T) {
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
	// Verify output is valid empty JSON array
	var result []interface{}
	err = json.Unmarshal(buf.Bytes(), &result)
	require.NoError(t, err)
	assert.Empty(t, result)
}

// A Spring Data page body ({"content": [...], "totalElements": N}) is not a
// shape DoList understands. It must fail naming its keys rather than print the
// empty state, which would tell the operator there are no sources (DIAG-02).
func TestListSourcesUnrecognisedListResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"content":[],"totalElements":0}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newListCmd()
	c.SetOut(&buf)
	c.SetErr(&buf)
	c.SilenceUsage = true
	err := c.Execute()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "unrecognised list response from /v2/api/sources")
	assert.Contains(t, err.Error(), "response keys: content, totalElements")
	assert.NotContains(t, buf.String(), "No sources found.")
	assert.Equal(t, 1, apierrors.ExitCodeFor(err))

	var apiErr *apierrors.APIError
	assert.False(t, errors.As(err, &apiErr), "an unrecognised list response is a plain error, not an API error")
}

// A Spring HATEOAS empty page carries no "_embedded" at all. That is a real
// empty result and must still print the empty state, in table and JSON mode.
func TestListSourcesEmptyHALPage(t *testing.T) {
	for _, jsonMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%v", jsonMode), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"page":{"size":20,"totalElements":0,"totalPages":0,"number":0}}`)
			}))
			defer srv.Close()

			var buf bytes.Buffer
			cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
			cmd.Output = output.NewWithWriter(&buf, &buf, jsonMode, false)

			c := newListCmd()
			c.SetOut(&buf)
			err := c.Execute()

			require.NoError(t, err)
			if !jsonMode {
				assert.Contains(t, buf.String(), "No sources found.")
				return
			}
			var result []interface{}
			require.NoError(t, json.Unmarshal(buf.Bytes(), &result))
			assert.Empty(t, result)
		})
	}
}
