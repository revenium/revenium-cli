package teams

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
)

// ---------------------------------------------------------------------------
// --fields on the teams read commands, in table output and under --json.
//
// A header name selects a column. A response key selects that key under --json
// and, on a Setting | Value table, the row it names. Under --json a name that
// matches no key writes nothing and the verdict is exit 4, never {} or [{}].
// ---------------------------------------------------------------------------

// fieldsANSI matches the SGR escapes lipgloss emits around table borders.
// output.NewWithWriter skips the wrapper that strips them in production.
var fieldsANSI = regexp.MustCompile("\x1b\\[[0-9;]*m")

// fieldsRun is one leaf command run with a --fields selection, keeping stdout
// and stderr in separate buffers so a warning line can be asserted exactly.
type fieldsRun struct {
	f      *output.Formatter
	out    bytes.Buffer
	errOut bytes.Buffer
}

// runFields points the API client at srv, installs a formatter with the given
// mode and selection, and executes c with args. The command must succeed; the
// --fields verdict is left for the caller to take with f.CheckFields().
func runFields(t *testing.T, srv *httptest.Server, c *cobra.Command, jsonMode bool, fields []string, args ...string) *fieldsRun {
	t.Helper()
	r := &fieldsRun{}
	cmd.APIClient = api.NewClient(srv.URL, "test-key", "", "", "", false)
	r.f = output.NewWithWriter(&r.out, &r.errOut, jsonMode, false)
	r.f.SetFields(fields)
	cmd.Output = r.f
	c.SetOut(&r.out)
	c.SetErr(&r.errOut)
	c.SetArgs(args)
	require.NoError(t, c.Execute())
	return r
}

// drawnCells returns the trimmed cells of every bordered table line in out.
// Row 0 is the header row.
func drawnCells(out string) [][]string {
	var rows [][]string
	for _, line := range strings.Split(fieldsANSI.ReplaceAllString(out, ""), "\n") {
		if !strings.Contains(line, "│") {
			continue
		}
		parts := strings.Split(line, "│")
		if len(parts) < 3 {
			continue
		}
		parts = parts[1 : len(parts)-1]
		cells := make([]string, len(parts))
		for i, p := range parts {
			cells[i] = strings.TrimSpace(p)
		}
		rows = append(rows, cells)
	}
	return rows
}

// decodeJSON decodes stdout into a generic value, failing the test on a parse
// error.
func decodeJSON(t *testing.T, out string) interface{} {
	t.Helper()
	var v interface{}
	require.NoError(t, json.Unmarshal([]byte(out), &v), "stdout must be one JSON document: %q", out)
	return v
}

// requireRefused asserts the run wrote nothing to stdout and that the verdict
// is exit 4 with a message naming every string in want.
func requireRefused(t *testing.T, r *fieldsRun, want ...string) {
	t.Helper()
	assert.Empty(t, r.out.String(), "a total miss must write nothing to stdout")
	err := r.f.CheckFields()
	require.Error(t, err)
	assert.Equal(t, 4, apierrors.ExitCodeFor(err))
	for _, w := range want {
		assert.Contains(t, err.Error(), w)
	}
}

// TestPrHealthGetFieldsSelectsKeys proves a response key selects the same data
// in both modes, and that a header name under --json is refused with exit 4
// rather than answered with {}.
func TestPrHealthGetFieldsSelectsKeys(t *testing.T) {
	const body = `{"agingDays":7,"rottingDays":9}`

	t.Run("table key selects row", func(t *testing.T) {
		srv, _ := prHealthGetStub(t, body)
		r := runFields(t, srv, newPrHealthGetCmd(), false, []string{"agingDays"}, "team-1")

		assert.Equal(t, [][]string{
			{"Setting", "Value"},
			{"agingDays", "7"},
		}, drawnCells(r.out.String()))
		assert.NotContains(t, r.out.String(), "rottingDays")
		assert.NoError(t, r.f.CheckFields())
	})

	t.Run("table key and header keep the key column for that row", func(t *testing.T) {
		srv, _ := prHealthGetStub(t, body)
		r := runFields(t, srv, newPrHealthGetCmd(), false, []string{"aging-days", "VALUE"}, "team-1")

		assert.Equal(t, [][]string{{"Setting", "Value"}, {"agingDays", "7"}}, drawnCells(r.out.String()))
		assert.NoError(t, r.f.CheckFields())
	})

	t.Run("json key", func(t *testing.T) {
		srv, _ := prHealthGetStub(t, body)
		r := runFields(t, srv, newPrHealthGetCmd(), true, []string{"agingDays"}, "team-1")

		assert.Equal(t, map[string]interface{}{"agingDays": float64(7)}, decodeJSON(t, r.out.String()))
		assert.NoError(t, r.f.CheckFields())
		assert.Empty(t, r.errOut.String())
	})

	t.Run("json header refused", func(t *testing.T) {
		srv, _ := prHealthGetStub(t, body)
		r := runFields(t, srv, newPrHealthGetCmd(), true, []string{"Value"}, "team-1")

		requireRefused(t, r, `"Value"`, "agingDays", "rottingDays")
	})

	t.Run("json partial miss", func(t *testing.T) {
		srv, _ := prHealthGetStub(t, body)
		r := runFields(t, srv, newPrHealthGetCmd(), true, []string{"agingDays", "zzz"}, "team-1")

		assert.Equal(t, map[string]interface{}{"agingDays": float64(7)}, decodeJSON(t, r.out.String()))
		assert.NoError(t, r.f.CheckFields())
		assert.Equal(t, "Warning: --fields: \"zzz\" matched no column or key in this output.\n", r.errOut.String())
	})

	t.Run("example line", func(t *testing.T) {
		assert.Contains(t, newPrHealthGetCmd().Example, "--json --fields agingDays")
	})
}

// TestAttributionIdentityPolicyGetFieldsSelectsKeys proves the policy key
// selects its row in table output and its key under --json, and that a header
// name under --json is refused with exit 4 rather than answered with {}.
func TestAttributionIdentityPolicyGetFieldsSelectsKeys(t *testing.T) {
	const body = `{"policy":"ALLOW_SELF_ASSERTED_UNVERIFIED"}`

	t.Run("table key selects row", func(t *testing.T) {
		srv, _ := attributionIdentityPolicyGetStub(t, body)
		r := runFields(t, srv, newAttributionIdentityPolicyGetCmd(), false, []string{"policy"}, "team-1")

		assert.Equal(t, [][]string{
			{"Setting", "Value"},
			{"policy", "ALLOW_SELF_ASSERTED_UNVERIFIED"},
		}, drawnCells(r.out.String()))
		assert.NoError(t, r.f.CheckFields())
	})

	t.Run("json key", func(t *testing.T) {
		srv, _ := attributionIdentityPolicyGetStub(t, body)
		r := runFields(t, srv, newAttributionIdentityPolicyGetCmd(), true, []string{"policy"}, "team-1")

		assert.Equal(t, map[string]interface{}{"policy": "ALLOW_SELF_ASSERTED_UNVERIFIED"}, decodeJSON(t, r.out.String()))
		assert.NoError(t, r.f.CheckFields())
		assert.Empty(t, r.errOut.String())
	})

	t.Run("json header refused", func(t *testing.T) {
		srv, _ := attributionIdentityPolicyGetStub(t, body)
		r := runFields(t, srv, newAttributionIdentityPolicyGetCmd(), true, []string{"Value"}, "team-1")

		requireRefused(t, r, `"Value"`, "policy")
	})

	t.Run("example line", func(t *testing.T) {
		assert.Contains(t, newAttributionIdentityPolicyGetCmd().Example, "--json --fields policy")
	})
}

// TestVerifiedDomainsListFieldsSelectsKeys proves a column header that
// normalises to a response key selects that key under --json, and a response
// key selects its column in table output.
func TestVerifiedDomainsListFieldsSelectsKeys(t *testing.T) {
	const body = `[{"domain":"acme.example","source":"ADMIN","joinPolicy":"REQUEST"}]`

	t.Run("json header that names a key", func(t *testing.T) {
		srv, _ := verifiedDomainsListStub(t, body)
		r := runFields(t, srv, newVerifiedDomainsListCmd(), true, []string{"Domain"}, "team-1")

		assert.Equal(t, []interface{}{
			map[string]interface{}{"domain": "acme.example"},
		}, decodeJSON(t, r.out.String()))
		assert.NoError(t, r.f.CheckFields())
		assert.Empty(t, r.errOut.String())
	})

	t.Run("json spaced header", func(t *testing.T) {
		srv, _ := verifiedDomainsListStub(t, body)
		r := runFields(t, srv, newVerifiedDomainsListCmd(), true, []string{"Join Policy"}, "team-1")

		assert.Equal(t, []interface{}{
			map[string]interface{}{"joinPolicy": "REQUEST"},
		}, decodeJSON(t, r.out.String()))
		assert.NoError(t, r.f.CheckFields())
	})

	t.Run("table key selects column", func(t *testing.T) {
		srv, _ := verifiedDomainsListStub(t, body)
		r := runFields(t, srv, newVerifiedDomainsListCmd(), false, []string{"joinPolicy"}, "team-1")

		assert.Equal(t, [][]string{{"Join Policy"}, {"REQUEST"}}, drawnCells(r.out.String()))
		assert.NoError(t, r.f.CheckFields())
	})

	t.Run("json same name twice emits one key", func(t *testing.T) {
		srv, _ := verifiedDomainsListStub(t, body)
		r := runFields(t, srv, newVerifiedDomainsListCmd(), true, []string{"Domain", "domain"}, "team-1")

		assert.Equal(t, []interface{}{
			map[string]interface{}{"domain": "acme.example"},
		}, decodeJSON(t, r.out.String()))
		assert.NoError(t, r.f.CheckFields())
		assert.Empty(t, r.errOut.String())
	})

	t.Run("example line", func(t *testing.T) {
		assert.Contains(t, newVerifiedDomainsListCmd().Example, "--json --fields domain")
	})
}

// settingsGetStub serves body for one GET path and fails the test on any other
// method or path.
func settingsGetStub(t *testing.T, path, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, path, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestPromptCaptureGetFieldsSelectsRows proves a response key selects its row
// in table output and its key under --json. maxPromptLength is chosen because
// systemMaxPromptLength contains it: only the exact key may be selected.
func TestPromptCaptureGetFieldsSelectsRows(t *testing.T) {
	const path = "/v2/api/teams/team-1/settings/prompts"
	const body = `{"enabled": true, "maxPromptLength": 4096, "systemMaxPromptLength": 8192}`

	t.Run("table key selects row", func(t *testing.T) {
		srv := settingsGetStub(t, path, body)
		r := runFields(t, srv, newPromptCaptureGetCmd(), false, []string{"maxPromptLength"}, "team-1")

		assert.Equal(t, [][]string{
			{"Setting", "Value"},
			{"maxPromptLength", "4096"},
		}, drawnCells(r.out.String()))
		assert.NoError(t, r.f.CheckFields())
	})

	t.Run("json key", func(t *testing.T) {
		srv := settingsGetStub(t, path, body)
		r := runFields(t, srv, newPromptCaptureGetCmd(), true, []string{"maxPromptLength"}, "team-1")

		assert.Equal(t, map[string]interface{}{"maxPromptLength": float64(4096)}, decodeJSON(t, r.out.String()))
		assert.NoError(t, r.f.CheckFields())
		assert.Empty(t, r.errOut.String())
	})
}

// TestCodingAssistantFilterGetFieldsSelectsRows proves a response key selects
// its row in table output and its key under --json.
func TestCodingAssistantFilterGetFieldsSelectsRows(t *testing.T) {
	const path = "/v2/api/teams/team-1/settings/coding-assistant-filter"
	const body = `{
		"enabled": true,
		"apiRateProviders": ["ClaudeCode", "CursorIde"],
		"defaultProviders": ["ClaudeCode"],
		"allowUserOverride": false,
		"persistence": "PERSISTED",
		"classificationSource": "AUTO",
		"confidence": 0.9,
		"needsReview": false
	}`

	t.Run("table key selects row", func(t *testing.T) {
		srv := settingsGetStub(t, path, body)
		r := runFields(t, srv, newCodingAssistantFilterGetCmd(), false, []string{"persistence"}, "team-1")

		assert.Equal(t, [][]string{
			{"Setting", "Value"},
			{"persistence", "PERSISTED"},
		}, drawnCells(r.out.String()))
		assert.NoError(t, r.f.CheckFields())
	})

	t.Run("json key", func(t *testing.T) {
		srv := settingsGetStub(t, path, body)
		r := runFields(t, srv, newCodingAssistantFilterGetCmd(), true, []string{"persistence"}, "team-1")

		assert.Equal(t, map[string]interface{}{"persistence": "PERSISTED"}, decodeJSON(t, r.out.String()))
		assert.NoError(t, r.f.CheckFields())
		assert.Empty(t, r.errOut.String())
	})
}
