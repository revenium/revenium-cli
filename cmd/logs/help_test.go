package logs

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUndocumentedHelp: every System log command opens its help with the
// undocumented-endpoint notice, carries the undocumented annotation that
// `revenium schema` reads, and keeps internal references out of its help.
// The rendered --help is checked as well as Long, because the notice is only
// useful if it is the first thing a reader sees. Help carries colour codes
// even when piped, so they are removed before the first line is read.
func TestUndocumentedHelp(t *testing.T) {
	group := newSystemCmd()
	list, _, err := group.Find([]string{"list"})
	require.NoError(t, err)
	require.Equal(t, "list", list.Name())
	get, _, err := group.Find([]string{"get"})
	require.NoError(t, err)
	require.Equal(t, "get", get.Name())

	for _, c := range []*cobra.Command{group, list, get} {
		name := c.CommandPath()
		assert.True(t, strings.HasPrefix(c.Long, undocumentedNotice), "%s: help must open with the notice", name)
		assert.Equal(t, "true", c.Annotations["undocumented"], "%s: must carry the undocumented annotation", name)
		for _, leak := range []string{".planning", "SLOG-", "<team>"} {
			assert.NotContains(t, c.Long, leak, "%s: help must not mention %q", name, leak)
		}
	}

	for _, sub := range []string{"", "list", "get"} {
		root := newSystemCmd()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		args := []string{"--help"}
		if sub != "" {
			args = []string{sub, "--help"}
		}
		root.SetArgs(args)
		require.NoError(t, root.Execute(), "system %s --help", sub)

		plain := sgr.ReplaceAllString(out.String(), "")
		first, _, _ := strings.Cut(plain, "\n")
		assert.Equal(t, undocumentedNotice, strings.TrimSpace(first), "system %s --help: the notice must be the first line", sub)
	}
}
