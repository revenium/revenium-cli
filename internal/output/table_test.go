package output

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apierrors "github.com/revenium/revenium-cli/internal/errors"
)

func TestTruncate_Short(t *testing.T) {
	result := Truncate("hello", 40)
	assert.Equal(t, "hello", result)
}

func TestTruncate_Long(t *testing.T) {
	input := "abcdefghijklmnopqrstuvwxyz0123456789abcdefghijklmn" // 50 chars
	result := Truncate(input, 40)
	runes := []rune(result)
	assert.Equal(t, 40, len(runes), "truncated result should be exactly maxLen runes")
	assert.True(t, strings.HasSuffix(result, "\u2026"), "should end with Unicode ellipsis")
}

func TestTruncate_Unicode(t *testing.T) {
	// Multi-byte characters should be truncated by rune, not byte
	input := "日本語のテスト文字列ですよ" // 12 runes, multi-byte
	result := Truncate(input, 5)
	runes := []rune(result)
	assert.Equal(t, 5, len(runes))
	assert.True(t, strings.HasSuffix(result, "\u2026"))
	// First 4 runes + ellipsis
	assert.Equal(t, "日本語の\u2026", result)
}

func TestTruncate_ExactLength(t *testing.T) {
	result := Truncate("hello", 5)
	assert.Equal(t, "hello", result, "no truncation at exact boundary")
}

func TestRenderTable_ProducesOutput(t *testing.T) {
	var buf bytes.Buffer
	f := NewWithWriter(&buf, &bytes.Buffer{}, false, false)

	err := f.RenderTable(TableDef{
		Headers:      []string{"ID", "Name"},
		StatusColumn: -1,
	}, [][]string{{"1", "Test"}})
	require.NoError(t, err)
	assert.NotEmpty(t, buf.String())
}

func TestRenderTable_Quiet(t *testing.T) {
	var buf bytes.Buffer
	f := NewWithWriter(&buf, &bytes.Buffer{}, false, true)

	err := f.RenderTable(TableDef{
		Headers:      []string{"ID", "Name"},
		StatusColumn: -1,
	}, [][]string{{"1", "Test"}})
	require.NoError(t, err)
	assert.Empty(t, buf.String(), "quiet mode should produce no table output")
}

func TestRenderTable_HasHeaders(t *testing.T) {
	var buf bytes.Buffer
	f := NewWithWriter(&buf, &bytes.Buffer{}, false, false)

	headers := []string{"ID", "Name", "Status"}
	err := f.RenderTable(TableDef{
		Headers:      headers,
		StatusColumn: 2,
	}, [][]string{{"1", "Test", "active"}})
	require.NoError(t, err)

	output := buf.String()
	for _, h := range headers {
		assert.Contains(t, output, h, "output should contain header: %s", h)
	}
}

func TestRenderTable_HasData(t *testing.T) {
	var buf bytes.Buffer
	f := NewWithWriter(&buf, &bytes.Buffer{}, false, false)

	err := f.RenderTable(TableDef{
		Headers:      []string{"ID", "Name"},
		StatusColumn: -1,
	}, [][]string{{"abc-123", "My Source"}, {"def-456", "Another"}})
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "abc-123")
	assert.Contains(t, output, "My Source")
	assert.Contains(t, output, "def-456")
	assert.Contains(t, output, "Another")
}

func TestStatusStyle(t *testing.T) {
	// statusStyle returns a lipgloss.Style - we verify it doesn't panic
	// and returns styles with the expected foreground colors
	s := statusStyle("active")
	rendered := s.Render("active")
	assert.NotEmpty(t, rendered)

	s2 := statusStyle("inactive")
	rendered2 := s2.Render("inactive")
	assert.NotEmpty(t, rendered2)

	s3 := statusStyle("pending")
	rendered3 := s3.Render("pending")
	assert.NotEmpty(t, rendered3)

	// Also test aliases
	_ = statusStyle("enabled")
	_ = statusStyle("disabled")
	_ = statusStyle("deleted")
	_ = statusStyle("draft")
	_ = statusStyle("unknown")

	// Job execution status tokens (Phase 12 — D-11 Option A)
	_ = statusStyle("SUCCESS")
	_ = statusStyle("FAILED")
	_ = statusStyle("CANCELLED")
	successOut := statusStyle("SUCCESS").Render("SUCCESS")
	failedOut := statusStyle("FAILED").Render("FAILED")
	assert.NotEqual(t, successOut, failedOut, "SUCCESS and FAILED must render with different colors")

	// "error" token (Phase 13 — Plan 13-01) — lowercase transactions status field
	// must land on the red arm alongside "failed".
	_ = statusStyle("error")
	errorOut := statusStyle("error").Render("error")
	defaultOut := statusStyle("anything-unknown").Render("anything-unknown")
	assert.NotEqual(t, errorOut, defaultOut, "\"error\" must render with non-default color")
	// Parity assertion: render the same fixed content under both keys; if both
	// land on the red arm the bytes are identical. (Plan 13-01 originally asked
	// for Render("failed")/Render("error") comparison, but the rendered string
	// embeds the input text — the canonical way to compare *styles* is to feed
	// both styles the same payload — Rule 1 fix at execution time.)
	failedOut = statusStyle("failed").Render("payload")
	errorParityOut := statusStyle("error").Render("payload")
	assert.Equal(t, failedOut, errorParityOut, "\"error\" and \"failed\" must share the red foreground")
}

// tableFormatter returns a table-mode formatter with the given --fields list
// (nil sets none) and its stdout and stderr buffers.
func tableFormatter(fields []string, quiet bool) (*Formatter, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	f := NewWithWriter(&out, &errOut, false, quiet)
	if fields != nil {
		f.SetFields(fields)
	}
	return f, &out, &errOut
}

// ansiEscape matches the SGR colour sequences a test formatter writes, since
// NewWithWriter does not strip them.
var ansiEscape = regexp.MustCompile("\x1b\\[[0-9;]*m")

// tableRows returns the rows of trimmed cells in a drawn table, header row
// first, with colour sequences removed. Border lines carry no `│` and are
// skipped; empty output gives nil.
func tableRows(drawn string) [][]string {
	var rows [][]string
	for _, line := range strings.Split(ansiEscape.ReplaceAllString(drawn, ""), "\n") {
		if !strings.Contains(line, "│") {
			continue
		}
		parts := strings.Split(line, "│")
		parts = parts[1 : len(parts)-1]
		row := make([]string, len(parts))
		for i, p := range parts {
			row[i] = strings.TrimSpace(p)
		}
		rows = append(rows, row)
	}
	return rows
}

func TestRenderTableFilters(t *testing.T) {
	def := TableDef{Headers: []string{"ID", "Name", "Status", "Join Policy"}, StatusColumn: 2}
	rows := [][]string{
		{"1", "First", "active", "OPEN"},
		{"2", "Second", "inactive", "CLOSED"},
	}

	t.Run("headers match ignoring case and punctuation", func(t *testing.T) {
		f, out, errOut := tableFormatter([]string{"id", "JOIN_policy"}, false)
		require.NoError(t, f.RenderTable(def, rows))
		assert.Equal(t, [][]string{{"ID", "Join Policy"}, {"1", "OPEN"}, {"2", "CLOSED"}}, tableRows(out.String()))
		require.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String())
	})

	t.Run("status column follows its column", func(t *testing.T) {
		got, gotRows, draw := newFieldSelection([]string{"status", "id"}).filterTable(def, rows)
		require.True(t, draw)
		assert.Equal(t, []string{"ID", "Status"}, got.Headers)
		assert.Equal(t, 1, got.StatusColumn)
		assert.Equal(t, [][]string{{"1", "active"}, {"2", "inactive"}}, gotRows)
	})

	t.Run("status column dropped becomes -1", func(t *testing.T) {
		got, _, draw := newFieldSelection([]string{"name"}).filterTable(def, rows)
		require.True(t, draw)
		assert.Equal(t, -1, got.StatusColumn)
	})

	t.Run("short rows are padded", func(t *testing.T) {
		_, gotRows, draw := newFieldSelection([]string{"ID", "Join Policy"}).filterTable(def, [][]string{{"1"}})
		require.True(t, draw)
		assert.Equal(t, [][]string{{"1", ""}}, gotRows)
	})

	t.Run("a def with no headers draws unchanged and is not judged", func(t *testing.T) {
		f, out, errOut := tableFormatter([]string{"zzz"}, false)
		require.NoError(t, f.RenderTable(TableDef{StatusColumn: -1}, [][]string{{"a", "b"}}))
		assert.Equal(t, [][]string{{"a", "b"}}, tableRows(out.String()))
		require.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String())
	})

	t.Run("zero match draws nothing and is exit 4", func(t *testing.T) {
		f, out, _ := tableFormatter([]string{"zzz"}, false)
		require.NoError(t, f.RenderTable(def, rows))
		assert.Empty(t, out.String())
		err := f.CheckFields()
		require.Error(t, err)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
		assert.Contains(t, err.Error(), "Available: ID, Join Policy, Name, Status")
	})
}

func TestRenderTableQuietStillJudges(t *testing.T) {
	def := TableDef{Headers: []string{"ID", "Name"}, StatusColumn: -1}
	rows := [][]string{{"1", "First"}}

	t.Run("zero match is exit 4", func(t *testing.T) {
		f, out, _ := tableFormatter([]string{"zzz"}, true)
		require.NoError(t, f.RenderTable(def, rows))
		assert.Empty(t, out.String())
		err := f.CheckFields()
		require.Error(t, err)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
	})

	t.Run("a match draws nothing and passes", func(t *testing.T) {
		f, out, errOut := tableFormatter([]string{"name"}, true)
		require.NoError(t, f.RenderTable(def, rows))
		assert.Empty(t, out.String())
		assert.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String())
	})
}
