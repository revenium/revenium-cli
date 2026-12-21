package anomalies

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	"github.com/revenium/revenium-cli/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListAnomalies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/api/sources/ai/anomaly", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"id": "anom-1", "name": "High Cost Alert", "label": "High Cost Alert", "enabled": true, "filters": null, "minSampleCount": null, "created": "2024-01-15T10:00:00Z"}]`)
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
	assert.Contains(t, out, "anom-1")
	assert.Contains(t, out, "High Cost Alert")
	assert.Contains(t, out, "Created")
	assert.Contains(t, out, "2024-01-15 10:00:00 UTC")
}

func TestListAnomaliesEmpty(t *testing.T) {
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
	assert.Contains(t, buf.String(), "No anomalies found.")
}

func TestListAnomaliesJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, scopedListFixture)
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
	assert.Len(t, result, 2)
	assert.Equal(t, "anom-1", result[0]["id"])
	assert.Equal(t, []interface{}{
		map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"},
		map[string]interface{}{"dimension": "MODEL", "operator": "IN", "values": []interface{}{"gpt-4o", "gpt-4.1"}},
	}, result[0]["filters"])
	assert.Equal(t, float64(30), result[0]["minSampleCount"])
	assert.Equal(t, true, result[0]["enabled"])
	assert.Contains(t, result[1], "filters")
	assert.Nil(t, result[1]["filters"])
	assert.Contains(t, result[1], "minSampleCount")
	assert.Nil(t, result[1]["minSampleCount"])
	assert.NotContains(t, result[0], "Filters", "--json stays the server resource, not table cells")
}

func TestListAnomaliesEmptyJSON(t *testing.T) {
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

// scopedListFixture holds two rules in the AIAnomalyResource_Read shape: one
// scoped by job type and model with a 30-sample floor, one unscoped and
// disabled with null filters and a null sample floor.
const scopedListFixture = `[
  {"id": "anom-1", "name": "Claim review quality", "label": "Claim review quality", "enabled": true,
   "filters": [
     {"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"},
     {"dimension": "MODEL", "operator": "IN", "values": ["gpt-4o", "gpt-4.1"]}
   ],
   "minSampleCount": 30, "created": "2026-10-01T10:00:00Z"},
  {"id": "anom-2", "name": "Tenant cost", "label": "Tenant cost", "enabled": false,
   "filters": null, "minSampleCount": null, "created": "2026-10-02T10:00:00Z"}
]`

func TestListAnomaliesRendersScope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, scopedListFixture)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newListCmd()
	c.SetOut(&buf)
	require.NoError(t, c.Execute())

	out := buf.String()
	assert.Contains(t, out, "TASK_TYPE IS claim-review; MODEL IN gpt-4o,gpt-4.1")
	assert.Contains(t, out, "30")
	assert.Contains(t, out, "enabled")
	assert.Contains(t, out, "disabled")
	assert.Contains(t, out, "—")

	var header string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "Min Samples") {
			header = line
			break
		}
	}
	require.NotEmpty(t, header, "table must have a Min Samples header")
	prev := -1
	for _, h := range []string{"ID", "Name", "Status", "Filters", "Min Samples", "Created"} {
		idx := strings.Index(header, h)
		require.GreaterOrEqual(t, idx, 0, "header %q missing", h)
		assert.Greater(t, idx, prev, "header %q out of order", h)
		prev = idx
	}
}

func TestAnomalyFiltersCellVerbatim(t *testing.T) {
	// "Re\u0301view" is a decomposed é: normalization would change its bytes.
	const doc = `{"id": "anom-1", "name": "R", "enabled": true, "filters": [
	  {"dimension": "TASK_TYPE", "operator": "IS", "value": "Re\u0301view;x"},
	  {"dimension": "MODEL", "operator": "IN", "values": ["zeta", "Alpha"]},
	  {"dimension": "AGENT", "operator": "STARTS_WITH", "value": "bot"}
	], "minSampleCount": 5}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, doc)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newGetCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"anom-1"})
	require.NoError(t, c.Execute())

	assert.Contains(t, buf.String(), "TASK_TYPE IS Re\u0301view;x; MODEL IN zeta,Alpha; AGENT STARTS_WITH bot")
}

func TestAnomalyMinSamplesNoExponent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id": "anom-1", "name": "R", "enabled": true, "filters": [], "minSampleCount": 2147483647}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newGetCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"anom-1"})
	require.NoError(t, c.Execute())

	out := buf.String()
	assert.Contains(t, out, "2147483647")
	assert.NotContains(t, out, "e+")
}
