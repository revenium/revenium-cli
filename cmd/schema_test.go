package cmd

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSchemaStillPrintsInQuietMode(t *testing.T) {
	oldOutput := Output
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	t.Cleanup(func() {
		Output = oldOutput
		quiet = false
		rootCmd.SetOut(nil)
		rootCmd.SetArgs(nil)
	})

	rootCmd.SetArgs([]string{"schema", "--quiet"})
	require.NoError(t, rootCmd.Execute())

	assert.Contains(t, out.String(), `"commands"`)
}

// TestSchemaUndocumented: a command carrying the undocumented annotation is
// marked undocumented in its schema entry, and a command without it has no
// undocumented key at all, so its entry is unchanged.
func TestSchemaUndocumented(t *testing.T) {
	run := func(*cobra.Command, []string) {}
	root := &cobra.Command{Use: "root"}
	root.AddCommand(
		&cobra.Command{Use: "a", Short: "annotated", Annotations: map[string]string{"undocumented": "true"}, Run: run},
		&cobra.Command{Use: "b", Short: "plain", Run: run},
	)

	entries := walkCommands(root, "")
	require.Len(t, entries, 2)
	for _, e := range entries {
		assert.Equal(t, e.Path == "a", e.Undocumented, "%s: only the annotated command is undocumented", e.Path)
	}

	// The JSON is what agents read, so the key is checked there.
	encoded := map[string]map[string]interface{}{}
	for _, e := range entries {
		raw, err := json.Marshal(e)
		require.NoError(t, err)
		var m map[string]interface{}
		require.NoError(t, json.Unmarshal(raw, &m))
		encoded[e.Path] = m
	}
	require.Contains(t, encoded, "a")
	require.Contains(t, encoded, "b")
	assert.Equal(t, true, encoded["a"]["undocumented"], "the annotated command must be marked undocumented")
	assert.NotContains(t, encoded["b"], "undocumented", "a command without the annotation must carry no undocumented key")
}
