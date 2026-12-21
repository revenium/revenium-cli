package models

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/api"
	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/revenium/revenium-cli/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runModelsLookup runs `models lookup` against the stub server with the given
// arguments and returns what it wrote to stdout.
func runModelsLookup(t *testing.T, srvURL string, jsonMode bool, args ...string) (string, error) {
	t.Helper()
	prevClient, prevOutput := cmd.APIClient, cmd.Output
	t.Cleanup(func() { cmd.APIClient, cmd.Output = prevClient, prevOutput })

	var stdout, stderr bytes.Buffer
	cmd.APIClient = api.NewClient(srvURL, "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&stdout, &stderr, jsonMode, false)

	c := newLookupCmd()
	c.SilenceUsage = true
	c.SilenceErrors = true
	c.SetOut(&stdout)
	c.SetErr(&stderr)
	c.SetArgs(args)
	err := c.Execute()
	return stdout.String(), err
}

// lookedUpID decodes the one JSON object a lookup prints and returns its id.
// A slice must not decode: lookup prints one object, never a list.
func lookedUpID(t *testing.T, out string) string {
	t.Helper()
	var obj map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(out), &obj), "stdout must be one JSON object: %q", out)
	var list []map[string]interface{}
	assert.Error(t, json.Unmarshal([]byte(out), &list), "stdout must not decode into a slice: %q", out)
	id, _ := obj["id"].(string)
	return id
}

// candidateLine returns the first line of msg that holds every one of parts.
func candidateLine(msg string, parts ...string) string {
	for _, line := range strings.Split(msg, "\n") {
		all := true
		for _, p := range parts {
			if !strings.Contains(line, p) {
				all = false
				break
			}
		}
		if all {
			return line
		}
	}
	return ""
}

// TestLookupModel covers the happy path in table mode: a name holding `/`
// is sent as the catalogue's query with exactMatch, never as a path segment.
func TestLookupModel(t *testing.T) {
	s, srv := newCatalogStub(t)
	out, err := runModelsLookup(t, srv.URL, false, "--name", "openai/gpt-4o-mini")
	require.NoError(t, err)

	u := onlyCatalogRequest(t, s)
	assert.Equal(t, "/v2/api/sources/ai/models", u.Path)
	assert.Equal(t, url.Values{"query": {"openai/gpt-4o-mini"}, "exactMatch": {"true"}}, catalogQuery(u),
		"lookup sends exactly query and exactMatch=true")
	assert.Equal(t, []string{"mdl-o1"}, tableIDs(out), "table output: %q", out)
	assert.Contains(t, out, "OPENROUTER")
}

// TestLookupModelJSON covers the happy path in JSON mode: one object, not a
// list.
func TestLookupModelJSON(t *testing.T) {
	s, srv := newCatalogStub(t)
	out, err := runModelsLookup(t, srv.URL, true, "--name", "openai/gpt-4o-mini")
	require.NoError(t, err)
	onlyCatalogRequest(t, s)
	assert.Equal(t, "mdl-o1", lookedUpID(t, out))
}

// TestLookupModelNotFound: a name no catalogue row has exits 3 with a message
// naming it, and prints nothing.
func TestLookupModelNotFound(t *testing.T) {
	_, srv := newCatalogStub(t)
	out, err := runModelsLookup(t, srv.URL, false, "--name", "typesafe/jev-1.14-20261014")
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitNotFound, apierrors.ExitCodeFor(err))
	var apiErr *apierrors.APIError
	require.True(t, errors.As(err, &apiErr), "want *APIError, got %T", err)
	assert.Equal(t, 404, apiErr.StatusCode)
	assert.Equal(t, `No model named "typesafe/jev-1.14-20261014" is in the catalog.`, apiErr.Message)
	assert.Empty(t, out)
}

// TestLookupModelAmbiguousCase: names that differ only in case are refused
// together; lookup does not prefer the row whose case matches exactly.
func TestLookupModelAmbiguousCase(t *testing.T) {
	_, srv := newCatalogStub(t)
	out, err := runModelsLookup(t, srv.URL, false, "--name", "gpt-4o-mini")
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
	var valErr *apierrors.ValidationError
	require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T", err)
	msg := valErr.Message
	assert.True(t, strings.HasPrefix(msg, `2 models are named "gpt-4o-mini"`), "message: %q", msg)
	assert.NotEmpty(t, candidateLine(msg, "mdl-g1", "OPENAI", "global"), "message: %q", msg)
	assert.NotEmpty(t, candidateLine(msg, "mdl-g2", "AZURE_OPENAI"), "message: %q", msg)
	assert.Contains(t, msg, "--provider")
	assert.Less(t, strings.Index(msg, "mdl-g1"), strings.Index(msg, "mdl-g2"), "candidates keep server order")
	assert.Empty(t, out)
}

func TestLookupCmdRegistered(t *testing.T) {
	found := false
	for _, c := range Cmd.Commands() {
		if c.Use == "lookup" {
			found = true
			break
		}
	}
	require.True(t, found, "lookup subcommand must be registered on models parent Cmd")
}

// TestLookupModelMissingRequired: omitting --name must error at the Cobra
// MarkFlagRequired layer before any HTTP round-trip. An unreachable BaseURL
// means an accidental HTTP attempt would surface a connection error instead
// of the expected Cobra one.
func TestLookupModelMissingRequired(t *testing.T) {
	var buf bytes.Buffer
	cmd.APIClient = api.NewClient("http://unused", "test-key", "", "", "", false)
	cmd.Output = output.NewWithWriter(&buf, &buf, false, false)

	c := newLookupCmd()
	c.SilenceUsage = true
	c.SilenceErrors = true
	c.SetOut(&buf)
	c.SetErr(&buf)
	c.SetArgs([]string{})

	err := c.Execute()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "name",
		"missing-flag error must name 'name' so users know what to add")
}

// lookupRefusal runs a lookup that must be refused with exit 4 and returns
// the refusal's message.
func lookupRefusal(t *testing.T, srvURL string, args ...string) string {
	t.Helper()
	out, err := runModelsLookup(t, srvURL, false, args...)
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err), "err: %v", err)
	var valErr *apierrors.ValidationError
	require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T", err)
	assert.Empty(t, out, "a refusal prints nothing on stdout")
	return valErr.Message
}

// TestLookupModelAmbiguousClone: a team copy of a global model shares its
// name and provider, so both are listed with their scope and --provider is
// not offered, because it cannot narrow them.
func TestLookupModelAmbiguousClone(t *testing.T) {
	_, srv := newCatalogStub(t)
	msg := lookupRefusal(t, srv.URL, "--name", "anthropic/claude-3-haiku")
	assert.True(t, strings.HasPrefix(msg, `2 models are named "anthropic/claude-3-haiku"`), "message: %q", msg)
	assert.NotEmpty(t, candidateLine(msg, "mdl-c1", "OPENROUTER", "global"), "message: %q", msg)
	assert.NotEmpty(t, candidateLine(msg, "mdl-c2", "OPENROUTER", "team Acme Team"), "message: %q", msg)
	assert.Contains(t, msg, "share one provider")
	assert.Contains(t, msg, `revenium models list --search "anthropic/claude-3-haiku" --json`)
	assert.NotContains(t, msg, "Narrow it with --provider")
}

// TestLookupModelProvider: --provider is sent beside query and exactMatch and
// narrows case variants to one model; a provider no candidate has is a miss.
func TestLookupModelProvider(t *testing.T) {
	s, srv := newCatalogStub(t)
	out, err := runModelsLookup(t, srv.URL, true, "--name", "gpt-4o-mini", "--provider", "OPENAI")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"query": {"gpt-4o-mini"}, "exactMatch": {"true"}, "provider": {"OPENAI"}},
		catalogQuery(onlyCatalogRequest(t, s)))
	assert.Equal(t, "mdl-g1", lookedUpID(t, out))

	_, srv = newCatalogStub(t)
	out, err = runModelsLookup(t, srv.URL, true, "--name", "gpt-4o-mini", "--provider", "AZURE_OPENAI")
	require.NoError(t, err)
	assert.Equal(t, "mdl-g2", lookedUpID(t, out))

	_, srv = newCatalogStub(t)
	out, err = runModelsLookup(t, srv.URL, false, "--name", "gpt-4o-mini", "--provider", "ANTHROPIC")
	require.Error(t, err)
	assert.Equal(t, apierrors.ExitNotFound, apierrors.ExitCodeFor(err))
	assert.Equal(t, `No model named "gpt-4o-mini" with provider "ANTHROPIC" is in the catalog.`, err.Error())
	assert.Empty(t, out)
}

// TestLookupModelServerError: a failed request is returned as it is, never
// reported as a miss or an ambiguity.
func TestLookupModelServerError(t *testing.T) {
	for _, tc := range []struct {
		status, exit int
	}{
		{500, apierrors.ExitGeneral},
		{403, apierrors.ExitAuth},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			s, srv := newCatalogStub(t)
			s.listStatus = tc.status
			out, err := runModelsLookup(t, srv.URL, false, "--name", "gpt-4o-mini")
			require.Error(t, err)
			assert.Equal(t, tc.exit, apierrors.ExitCodeFor(err), "err: %v", err)
			assert.NotContains(t, err.Error(), "No model named")
			assert.NotContains(t, err.Error(), "will not pick")
			assert.Empty(t, out)
		})
	}
}

// TestLookupModelBlankRefused: a blank --name or --provider is refused before
// any request; sending it would fetch every row of the catalogue.
func TestLookupModelBlankRefused(t *testing.T) {
	for _, tc := range []struct {
		label string
		args  []string
	}{
		{"empty name", []string{"--name", ""}},
		{"spaces name", []string{"--name", "   "}},
		{"empty provider", []string{"--name", "x", "--provider", ""}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			s, srv := newCatalogStub(t)
			out, err := runModelsLookup(t, srv.URL, false, tc.args...)
			require.Error(t, err)
			assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err), "err: %v", err)
			assert.Empty(t, s.requests(), "a blank value must be refused before any request")
			assert.Empty(t, out)
		})
	}
}

// TestLookupModelBackstop: a host that ignores exactMatch answers substring
// hits; only the row whose name really is --name (ignoring case) counts.
func TestLookupModelBackstop(t *testing.T) {
	s, srv := newCatalogStub(t)
	s.ignoreExactMatch = true
	out, err := runModelsLookup(t, srv.URL, true, "--name", "openai/gpt-4o-mini")
	require.NoError(t, err)
	assert.Equal(t, "mdl-o1", lookedUpID(t, out))
}

// TestLookupModelAcrossPages: matches split across pages are all counted, so
// a two-row result is refused rather than read as one.
func TestLookupModelAcrossPages(t *testing.T) {
	s, srv := newCatalogStub(t)
	s.onePerPage = true
	msg := lookupRefusal(t, srv.URL, "--name", "gpt-4o-mini")
	assert.GreaterOrEqual(t, len(s.requests()), 2, "every page must be fetched")
	assert.True(t, strings.HasPrefix(msg, `2 models are named "gpt-4o-mini"`), "message: %q", msg)
	assert.NotEmpty(t, candidateLine(msg, "mdl-g1"), "message: %q", msg)
	assert.NotEmpty(t, candidateLine(msg, "mdl-g2"), "message: %q", msg)
}

// TestLookupModelEncoding: names holding `@`, `:` and `/` reach the server
// byte for byte and resolve.
func TestLookupModelEncoding(t *testing.T) {
	for _, tc := range []struct{ name, id string }{
		{"claude-3-5-sonnet@20240620", "mdl-a1"},
		{"meta/llama:free", "mdl-m1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, srv := newCatalogStub(t)
			out, err := runModelsLookup(t, srv.URL, true, "--name", tc.name)
			require.NoError(t, err)
			u := onlyCatalogRequest(t, s)
			assert.Equal(t, tc.name, u.Query().Get("query"), "the name must arrive byte for byte")
			assert.Equal(t, tc.id, lookedUpID(t, out))
		})
	}
}

// TestModelAmbiguityCapsAndSanitizes: the refusal lists at most 20
// candidates and says how many more matched; server-supplied cells lose their
// control bytes and are capped at 128 bytes.
func TestModelAmbiguityCapsAndSanitizes(t *testing.T) {
	label := strings.Repeat("L", 200)
	rows := make([]map[string]interface{}, 25)
	for i := range rows {
		rows[i] = catalogRow("mdl-"+strconv.Itoa(100+i), "same-name", "OPENROUTER")
	}
	rows[0]["name"] = "evil\x1b[31m\nname"
	rows[1]["team"] = map[string]interface{}{"id": "tm-9", "label": label}

	err := modelAmbiguity("same-name", "", rows)
	var valErr *apierrors.ValidationError
	require.True(t, errors.As(err, &valErr), "want *ValidationError, got %T", err)
	msg := valErr.Message

	lines := strings.Split(msg, "\n")
	assert.True(t, strings.HasPrefix(lines[0], `25 models are named "same-name"`), "first line: %q", lines[0])
	candidates := 0
	for _, line := range lines[1:] {
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "  and ") {
			candidates++
		}
	}
	assert.Equal(t, 20, candidates, "message: %q", msg)
	assert.Contains(t, msg, "\n  and 5 more\n")
	assert.NotEmpty(t, candidateLine(msg, "mdl-119"), "the 20th row is listed")
	assert.Empty(t, candidateLine(msg, "mdl-120"), "the 21st row is not listed")

	assert.NotContains(t, msg, "\x1b")
	assert.NotEmpty(t, candidateLine(msg, "evil[31mname", "mdl-100"), "message: %q", msg)
	assert.NotContains(t, msg, strings.Repeat("L", 129))
	assert.NotEmpty(t, candidateLine(msg, "mdl-101", "team "+strings.Repeat("L", 100)), "message: %q", msg)
}

// TestModelScope: a null or absent team is global; a team row is named by
// its label, or by its id when the label is empty.
func TestModelScope(t *testing.T) {
	assert.Equal(t, "global", modelScope(map[string]interface{}{"team": nil}))
	assert.Equal(t, "global", modelScope(map[string]interface{}{}))
	assert.Equal(t, "team Acme Team", modelScope(map[string]interface{}{
		"team": map[string]interface{}{"id": "tm-1", "resourceType": "organization", "label": "Acme Team"},
	}))
	assert.Equal(t, "team tm-1", modelScope(map[string]interface{}{
		"team": map[string]interface{}{"id": "tm-1", "label": ""},
	}))
}
