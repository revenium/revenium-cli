package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	apierrors "github.com/revenium/revenium-cli/internal/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// classifyPath carries a query string on purpose: no error may echo it.
const classifyPath = "/v2/api/things?page=0&size=100"

const classifyErrPrefix = "unrecognised list response from /v2/api/things:"

// TestClassifyListWrapper pins the verdict for every list-response shape the
// CLI can meet. A row returns exactly the listed record ids, or an error
// holding every listed fragment.
func TestClassifyListWrapper(t *testing.T) {
	tests := []struct {
		name    string
		body    string // decoded with json.Unmarshal; "" means a nil map
		wantIDs []string
		wantErr []string
	}{
		{
			name:    "hal_items",
			body:    `{"_embedded":{"thingResourceList":[{"id":"a"},{"id":"b"}]},"page":{"totalElements":2,"totalPages":1,"number":0}}`,
			wantIDs: []string{"a", "b"},
		},
		{
			name:    "hal_single_item",
			body:    `{"_embedded":{"thingResourceList":[{"id":"a"}]},"page":{"totalElements":1,"totalPages":1,"number":0}}`,
			wantIDs: []string{"a"},
		},
		{
			name:    "hal_empty_array",
			body:    `{"_embedded":{"thingResourceList":[]},"page":{"totalElements":0}}`,
			wantIDs: []string{},
		},
		{
			name:    "empty_page_no_embedded",
			body:    `{"page":{"size":20,"totalElements":0,"totalPages":0,"number":0}}`,
			wantIDs: []string{},
		},
		{
			name:    "one_past_last_page",
			body:    `{"page":{"size":20,"totalElements":3,"totalPages":1,"number":1}}`,
			wantIDs: []string{},
		},
		{
			name:    "last_page_missing_embedded",
			body:    `{"page":{"size":20,"totalElements":3,"totalPages":1,"number":0}}`,
			wantErr: []string{`no "_embedded" collection`, "response keys: page"},
		},
		{
			name:    "links_only",
			body:    `{"_links":{"self":{"href":"x"}}}`,
			wantIDs: []string{},
		},
		{
			name:    "links_and_empty_embedded",
			body:    `{"_links":{},"_embedded":{}}`,
			wantIDs: []string{},
		},
		{
			name:    "empty_embedded_zero_page",
			body:    `{"_embedded":{},"page":{"totalElements":0}}`,
			wantIDs: []string{},
		},
		{
			name:    "embedded_holds_no_list",
			body:    `{"_embedded":{"thing":{"id":"x"}},"page":{"totalElements":1}}`,
			wantErr: []string{`"_embedded" holds no list (its keys: thing; response keys: _embedded, page)`},
		},
		{
			name:    "spring_page",
			body:    `{"content":[{"id":"a"}],"totalElements":1}`,
			wantErr: []string{"response keys: content, totalElements"},
		},
		{
			name:    "empty_object",
			body:    `{}`,
			wantErr: []string{"response keys: (none)"},
		},
		{
			name:    "nil_map",
			body:    "",
			wantErr: []string{"response keys: (none)"},
		},
		{
			name:    "single_entity",
			body:    `{"id":"x","name":"y","_links":{}}`,
			wantErr: []string{"response keys: _links, id, name"},
		},
		{
			name:    "string_items",
			body:    `{"_embedded":{"items":["a","b"]}}`,
			wantErr: []string{`"_embedded.items" holds string values, not records`},
		},
		{
			name:    "mixed_items",
			body:    `{"_embedded":{"items":[{"id":"a"},7]}}`,
			wantErr: []string{"holds number values"},
		},
		{
			name:    "two_lists",
			body:    `{"_embedded":{"zList":[{"id":"z"}],"aList":[{"id":"a"}]}}`,
			wantIDs: []string{"a"},
		},
		{
			name:    "total_elements_string",
			body:    `{"page":{"totalElements":"0"}}`,
			wantErr: []string{`no "_embedded" collection`, "response keys: page"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var wrapper map[string]interface{}
			if tt.body != "" {
				require.NoError(t, json.Unmarshal([]byte(tt.body), &wrapper))
			}

			items, err := classifyListWrapper(classifyPath, wrapper)

			if tt.wantErr != nil {
				require.Error(t, err)
				assert.Nil(t, items)
				msg := err.Error()
				assert.True(t, strings.HasPrefix(msg, classifyErrPrefix), "error %q does not start with %q", msg, classifyErrPrefix)
				for _, fragment := range tt.wantErr {
					assert.Contains(t, msg, fragment)
				}
				assert.NotContains(t, msg, "?")
				assert.NotContains(t, msg, "page=")
				assert.NotContains(t, msg, "size=")
				return
			}

			require.NoError(t, err)
			require.NotNil(t, items, "an empty result is an empty slice, not nil")
			ids := make([]string, 0, len(items))
			for _, item := range items {
				ids = append(ids, fmt.Sprint(item["id"]))
			}
			assert.Equal(t, tt.wantIDs, ids)
		})
	}
}

// TestClassifyListWrapperIsDeterministic guards against Go's random map order
// choosing a different "_embedded" array from one call to the next.
func TestClassifyListWrapperIsDeterministic(t *testing.T) {
	var wrapper map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(`{"_embedded":{"zList":[{"id":"z"}],"aList":[{"id":"a"}]}}`), &wrapper))

	for i := 0; i < 100; i++ {
		items, err := classifyListWrapper(classifyPath, wrapper)
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.Equal(t, "a", items[0]["id"], "call %d chose a different array", i)
	}
}

// TestClassifyListWrapperErrorNamesKeysOnly pins what an error may contain: key
// names made safe for a terminal, never a value, and a bounded amount of either.
func TestClassifyListWrapperErrorNamesKeysOnly(t *testing.T) {
	t.Run("no_values", func(t *testing.T) {
		_, err := classifyListWrapper(classifyPath, map[string]interface{}{"leak": "VALUE-MUST-NOT-PRINT"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "leak")
		assert.NotContains(t, err.Error(), "VALUE-MUST-NOT-PRINT")
	})

	t.Run("no_control_runes", func(t *testing.T) {
		key := "\x1b]0;pwn\x07"
		_, err := classifyListWrapper(classifyPath, map[string]interface{}{key: 1})
		require.Error(t, err)
		msg := err.Error()
		assert.Contains(t, msg, "]0;pwn")
		for _, r := range msg {
			assert.False(t, r < 0x20 || r == 0x7f, "error carries control rune %U: %q", r, msg)
		}
	})

	t.Run("at_most_twenty_names", func(t *testing.T) {
		wrapper := map[string]interface{}{}
		names := make([]string, 0, 20)
		for i := 0; i < 25; i++ {
			name := fmt.Sprintf("k%02d", i)
			wrapper[name] = i
			if i < 20 {
				names = append(names, name)
			}
		}
		_, err := classifyListWrapper(classifyPath, wrapper)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "(response keys: "+strings.Join(names, ", ")+", … (5 more))")
		assert.NotContains(t, err.Error(), "k20")
	})

	t.Run("long_name_capped", func(t *testing.T) {
		long := strings.Repeat("x", 200)
		_, err := classifyListWrapper(classifyPath, map[string]interface{}{long: 1})
		require.Error(t, err)
		assert.Contains(t, err.Error(), strings.Repeat("x", maxKeyNameBytes))
		assert.NotContains(t, err.Error(), strings.Repeat("x", maxKeyNameBytes+1))
	})

	t.Run("long_name_capped_on_rune_boundary", func(t *testing.T) {
		long := strings.Repeat("é", 100) // two bytes each
		_, err := classifyListWrapper(classifyPath, map[string]interface{}{long: 1})
		require.Error(t, err)
		assert.True(t, utf8.ValidString(err.Error()), "truncation split a rune")
		assert.Contains(t, err.Error(), strings.Repeat("é", maxKeyNameBytes/2))
		assert.NotContains(t, err.Error(), strings.Repeat("é", maxKeyNameBytes/2+1))
	})
}

// TestClassifyListWrapperIsPlainError keeps the error off the API-error path,
// so a response the CLI cannot read exits 1 rather than borrowing an HTTP code.
func TestClassifyListWrapperIsPlainError(t *testing.T) {
	_, err := classifyListWrapper(classifyPath, map[string]interface{}{"content": []interface{}{}})
	require.Error(t, err)

	var apiErr *apierrors.APIError
	assert.False(t, errors.As(err, &apiErr))
	assert.Equal(t, apierrors.ExitGeneral, apierrors.ExitCodeFor(err))
}
