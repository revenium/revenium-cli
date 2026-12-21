package dryrun

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/revenium/revenium-cli/internal/output"
)

// previewNote is the stderr line a preview with a --fields list ends with. It
// must equal the formatter's own note; the test failing on drifted wording is
// intended.
const previewNote = "Warning: --fields is not applied to a dry-run preview; the real run applies it to the command's output.\n"

// TestRenderJSONIgnoresFields pins that a dry-run preview is the CLI's own
// envelope, not API data, so --fields never narrows it or judges it.
func TestRenderJSONIgnoresFields(t *testing.T) {
	var out, errOut bytes.Buffer
	f := output.NewWithWriter(&out, &errOut, true, false)
	f.SetFields([]string{"x"})

	require.NoError(t, Render(f, "POST", "source", "/v2/api/sources", map[string]interface{}{"name": "n"}))
	assert.JSONEq(t,
		`{"dry_run":true,"action":"POST","resource":"source","path":"/v2/api/sources","body":{"name":"n"}}`,
		out.String())
	assert.NoError(t, f.CheckFields())
	assert.NotContains(t, errOut.String(), "matched no column or key",
		"the preview is never judged against the list")
}

// TestRenderNotesFieldsNotApplied proves a preview prints whole under any
// --fields list and that the verdict then says, on stderr, that the list does
// not apply to a preview.
func TestRenderNotesFieldsNotApplied(t *testing.T) {
	t.Run("json prints the whole envelope and the note", func(t *testing.T) {
		var out, errOut bytes.Buffer
		f := output.NewWithWriter(&out, &errOut, true, false)
		f.SetFields([]string{"zzz"})

		require.NoError(t, Render(f, "POST", "source", "/v2/api/sources", map[string]interface{}{"name": "n"}))
		assert.JSONEq(t,
			`{"dry_run":true,"action":"POST","resource":"source","path":"/v2/api/sources","body":{"name":"n"}}`,
			out.String())
		assert.Empty(t, errOut.String(), "the note waits for the verdict")
		require.NoError(t, f.CheckFields())
		assert.Equal(t, previewNote, errOut.String())
	})

	t.Run("table prints the prose summary and the note", func(t *testing.T) {
		var out, errOut bytes.Buffer
		f := output.NewWithWriter(&out, &errOut, false, false)
		f.SetFields([]string{"zzz"})

		require.NoError(t, Render(f, "POST", "source", "/v2/api/sources", nil))
		assert.Equal(t, "Dry run: POST source\n  Path: /v2/api/sources\n\nNo changes were made.\n", out.String())
		require.NoError(t, f.CheckFields())
		assert.Equal(t, previewNote, errOut.String())
	})

	t.Run("without a selection there is no note", func(t *testing.T) {
		var out, errOut bytes.Buffer
		f := output.NewWithWriter(&out, &errOut, true, false)

		require.NoError(t, Render(f, "POST", "source", "/v2/api/sources", nil))
		require.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String())
	})
}
