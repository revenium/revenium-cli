package api

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxListedKeys caps how many key names an unrecognised-list error prints.
// The keys come from the server, so the error must stay bounded however many
// it sends.
const maxListedKeys = 20

// maxKeyNameBytes caps the length of each key name an error prints.
const maxKeyNameBytes = 64

// classifyListWrapper decides what a decoded list-response object holds. It is
// the single place that decision is made, so an envelope the CLI does not
// understand becomes an error instead of an empty result that reads as
// "nothing there" (DIAG-02). The rules are evaluated in order.
//
// R1. When "_embedded" is an object holding at least one array, the array under
// the lexicographically smallest key is used, so the choice is the same on
// every call. If every element is a JSON object, those records are returned in
// the server's order; an empty array is an empty result. If any element is not
// an object, the response is an error naming that key and the kind of value it
// holds, rather than a list with the values silently dropped.
//
// R2. When R1 found no array, the response is a genuinely empty page, and an
// empty result with no error, if any of these holds: "page.totalElements" is the
// JSON number 0; "page.number" and "page.totalPages" are both numbers and the
// page number is at or past the page count (a page requested beyond the last);
// or the only top-level key is "_links", or the keys are "_links" plus an empty
// "_embedded" object (a non-paged HAL collection with no content).
//
// R3. Anything else is an error. When "_embedded" is a non-empty object holding
// no array, the error names its keys; otherwise it says there is no "_embedded"
// collection. A nil map, which is what a literal JSON null decodes to, and an
// empty object both name "(none)" as the response keys.
//
// Errors are plain fmt errors, never *errors.APIError, so they exit 1. They name
// key names only and never a value from the response, because values can carry
// customer data; each name has its control runes removed and is capped in
// length, the lists are sorted and capped in count, and the query string is
// removed from the path.
func classifyListWrapper(path string, wrapper map[string]interface{}) ([]map[string]interface{}, error) {
	embedded, embeddedIsObject := wrapper["_embedded"].(map[string]interface{})

	// R1.
	if embeddedIsObject {
		for _, key := range sortedMapKeys(embedded) {
			values, ok := embedded[key].([]interface{})
			if !ok {
				continue
			}
			records := make([]map[string]interface{}, 0, len(values))
			for _, value := range values {
				record, ok := value.(map[string]interface{})
				if !ok {
					return nil, fmt.Errorf(
						"unrecognised list response from %s: \"_embedded.%s\" holds %s values, not records (response keys: %s)",
						safeListPath(path), safeKeyName(key), jsonValueKind(value), renderKeyList(sortedMapKeys(wrapper)))
				}
				records = append(records, record)
			}
			return records, nil
		}
	}

	// R2.
	if isEmptyListPage(wrapper, embedded, embeddedIsObject) {
		return []map[string]interface{}{}, nil
	}

	// R3.
	if embeddedIsObject && len(embedded) > 0 {
		return nil, fmt.Errorf(
			"unrecognised list response from %s: \"_embedded\" holds no list (its keys: %s; response keys: %s)",
			safeListPath(path), renderKeyList(sortedMapKeys(embedded)), renderKeyList(sortedMapKeys(wrapper)))
	}
	return nil, fmt.Errorf(
		"unrecognised list response from %s: no \"_embedded\" collection (response keys: %s)",
		safeListPath(path), renderKeyList(sortedMapKeys(wrapper)))
}

// isEmptyListPage reports whether a response with no usable "_embedded" array
// is a genuinely empty page (rule R2).
func isEmptyListPage(wrapper, embedded map[string]interface{}, embeddedIsObject bool) bool {
	if page, ok := wrapper["page"].(map[string]interface{}); ok {
		if total, ok := page["totalElements"].(float64); ok && total == 0 {
			return true
		}
		number, numberOK := page["number"].(float64)
		totalPages, totalPagesOK := page["totalPages"].(float64)
		if numberOK && totalPagesOK && number >= totalPages {
			return true
		}
	}

	_, hasLinks := wrapper["_links"]
	switch {
	case len(wrapper) == 1 && hasLinks:
		return true
	case len(wrapper) == 2 && hasLinks && embeddedIsObject && len(embedded) == 0:
		return true
	}
	return false
}

// sortedMapKeys returns the keys of m in lexicographic order. A nil map has none.
func sortedMapKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// renderKeyList prints key names for an error: each made safe, sorted, joined
// with ", ", and limited to maxListedKeys names with a count of the rest.
func renderKeyList(keys []string) string {
	if len(keys) == 0 {
		return "(none)"
	}
	names := make([]string, len(keys))
	for i, key := range keys {
		names[i] = safeKeyName(key)
	}
	sort.Strings(names)
	if len(names) <= maxListedKeys {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s, … (%d more)", strings.Join(names[:maxListedKeys], ", "), len(names)-maxListedKeys)
}

// safeKeyName drops every control rune from a server-supplied key name, so it
// cannot carry a terminal escape sequence, and caps it at maxKeyNameBytes on a
// rune boundary.
func safeKeyName(key string) string {
	clean := stripControlRunes(key)
	if len(clean) <= maxKeyNameBytes {
		return clean
	}
	cut := maxKeyNameBytes
	for cut > 0 && !utf8.RuneStart(clean[cut]) {
		cut--
	}
	return clean[:cut]
}

// safeListPath removes the query string from a request path and drops any
// control runes, so an error names the endpoint and nothing a caller appended.
func safeListPath(path string) string {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	return stripControlRunes(path)
}

func stripControlRunes(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// jsonValueKind names the JSON kind of a decoded value that is not an object.
func jsonValueKind(value interface{}) string {
	switch value.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	case []interface{}:
		return "array"
	default:
		return "non-object"
	}
}
