package alerts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	"github.com/revenium/revenium-cli/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBudgetUpdate(t *testing.T) {
	var receivedBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/api/sources/ai/anomaly/anom-1", r.URL.Path)
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"id":              "anom-1",
				"name":            "Old Budget",
				"budgetThreshold": 5000,
				"currency":        "USD",
			})
			return
		}
		assert.Equal(t, "PUT", r.Method)
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &receivedBody)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id": "anom-1", "label": "Updated Budget", "created": "2026-01-15T10:00:00Z"}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newBudgetUpdateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"anom-1", "--threshold", "10000"})
	err := c.Execute()

	require.NoError(t, err)
	out := buf.String()
	assert.Contains(t, out, "Updated Budget")
	assert.Equal(t, float64(10000), receivedBody["budgetThreshold"])
}

func TestBudgetUpdateNoFields(t *testing.T) {
	var buf bytes.Buffer
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newBudgetUpdateCmd()
	c.SetOut(&buf)
	c.SetErr(&buf)
	c.SetArgs([]string{"anom-1"})
	err := c.Execute()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no fields specified to update")
}

// TestBudgetUpdatePreservesScope pins the third PUT path on the anomaly
// resource: a budget update must send the rule's stored filters and
// minSampleCount back unchanged (JOBS-22, "any update path").
func TestBudgetUpdatePreservesScope(t *testing.T) {
	var rawPut []byte
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		assert.Equal(t, "/v2/api/sources/ai/anomaly/anom-1", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			fmt.Fprint(w, `{
  "id": "anom-1",
  "name": "Old Budget",
  "label": "Old Budget",
  "metricType": "TOTAL_COST",
  "alertType": "CUMULATIVE_USAGE",
  "operatorType": "GREATER_THAN",
  "threshold": 5000,
  "periodDuration": "MONTHLY",
  "enabled": true,
  "firing": false,
  "filters": [{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"}],
  "minSampleCount": 30,
  "team": {"id": "team-x"},
  "created": "2026-10-01T10:00:00Z"
}`)
			return
		}
		assert.Equal(t, "PUT", r.Method)
		rawPut, _ = io.ReadAll(r.Body)
		fmt.Fprint(w, `{"id": "anom-1", "label": "X"}`)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newBudgetUpdateCmd()
	c.SetOut(&buf)
	c.SetArgs([]string{"anom-1", "--name", "X"})
	err := c.Execute()

	assert.Equal(t, 2, requests)
	require.NoError(t, err)
	var put map[string]interface{}
	require.NoError(t, json.Unmarshal(rawPut, &put))
	assert.Equal(t, "X", put["name"])
	assert.Equal(t, []interface{}{
		map[string]interface{}{"dimension": "TASK_TYPE", "operator": "IS", "value": "claim-review"},
	}, put["filters"])
	assert.Equal(t, float64(30), put["minSampleCount"])
	assert.Equal(t, "team-x", put["teamId"])
}
