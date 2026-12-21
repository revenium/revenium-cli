package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apierrors "github.com/revenium/revenium-cli/internal/errors"
)

// kvDef is a key/value table shaped like the `Setting | Value` settings
// tables: column 0 holds a response key.
var kvDef = TableDef{Headers: []string{"Setting", "Value"}, StatusColumn: -1, KeyValue: true}

// kvRows are kvDef's rows.
var kvRows = [][]string{{"agingDays", "7"}, {"rottingDays", "9"}}

// kvCells is every cell of kvRows and kvDef's headers, the only text a
// narrowed key/value table may show.
var kvCells = map[string]bool{"Setting": true, "Value": true, "agingDays": true, "7": true, "rottingDays": true, "9": true}

func TestKeyValueRows(t *testing.T) {
	cases := []struct {
		name   string
		fields []string
		want   [][]string
	}{
		{"row by key keeps both columns", []string{"agingDays"},
			[][]string{{"Setting", "Value"}, {"agingDays", "7"}}},
		{"header keeps one column and every row", []string{"Value"},
			[][]string{{"Value"}, {"7"}, {"9"}}},
		{"row and header keep the key column", []string{"agingDays", "Value"},
			[][]string{{"Setting", "Value"}, {"agingDays", "7"}}},
		{"row key spelled loosely", []string{"aging-days"},
			[][]string{{"Setting", "Value"}, {"agingDays", "7"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, out, errOut := tableFormatter(c.fields, false)
			require.NoError(t, f.RenderTable(kvDef, kvRows))
			got := tableRows(out.String())
			assert.Equal(t, c.want, got)
			for _, row := range got {
				for _, cell := range row {
					assert.True(t, kvCells[cell], "cell %q was not in the input", cell)
				}
			}
			require.NoError(t, f.CheckFields())
			assert.Empty(t, errOut.String())
		})
	}

	t.Run("KeyValue follows column 0", func(t *testing.T) {
		sel := newFieldSelection([]string{"agingDays"})
		def, _, draw := sel.filterTable(kvDef, kvRows)
		require.True(t, draw)
		assert.True(t, def.KeyValue, "column 0 survived, so the narrowed def is still key/value")

		sel = newFieldSelection([]string{"Value"})
		def, _, draw = sel.filterTable(kvDef, kvRows)
		require.True(t, draw)
		assert.False(t, def.KeyValue, "column 0 was dropped, so the narrowed def is not key/value")
	})

	t.Run("a name matching neither draws nothing and is judged", func(t *testing.T) {
		f, out, _ := tableFormatter([]string{"zzz"}, false)
		require.NoError(t, f.RenderTable(kvDef, kvRows))
		assert.Empty(t, out.String())
		err := f.CheckFields()
		require.Error(t, err)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
		assert.Contains(t, err.Error(), "Available: Setting, Value, agingDays, rottingDays")
	})

	t.Run("rows are not selectable without KeyValue", func(t *testing.T) {
		plain := kvDef
		plain.KeyValue = false
		f, out, _ := tableFormatter([]string{"agingDays"}, false)
		require.NoError(t, f.RenderTable(plain, kvRows))
		assert.Empty(t, out.String())
		err := f.CheckFields()
		require.Error(t, err)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
	})
}

// TestKeyValueRowsNeedATopLevelKey proves a key/value row is selectable only
// when its label normalises to a top-level key of the response, so a table
// never accepts a row name that --json refuses.
func TestKeyValueRowsNeedATopLevelKey(t *testing.T) {
	keyed := TableDef{Headers: []string{"Metric", "Value"}, StatusColumn: -1, KeyValue: true,
		Keys: []string{"jobType", "totalCost"}}
	rows := [][]string{{"Job Type", "review"}, {"Total Cost", "$2.50"}, {"Cost Per Unit", "$4.25"}}

	t.Run("a label that is not a top-level key draws nothing and exits 4", func(t *testing.T) {
		f, out, _ := tableFormatter([]string{"Cost Per Unit"}, false)
		require.NoError(t, f.RenderTable(keyed, rows))
		assert.Empty(t, out.String())
		err := f.CheckFields()
		require.Error(t, err)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
		_, avail, found := strings.Cut(err.Error(), "Available: ")
		require.True(t, found, "error: %q", err.Error())
		assert.True(t, strings.HasPrefix(avail, "Job Type, Metric, Total Cost, Value."), "available: %q", avail)
		assert.NotContains(t, avail, "Cost Per Unit", "a label that cannot select must not be offered")
	})

	t.Run("a label and its key draw the same one-row table", func(t *testing.T) {
		draw := func(name string) string {
			f, out, _ := tableFormatter([]string{name}, false)
			require.NoError(t, f.RenderTable(keyed, rows))
			require.NoError(t, f.CheckFields())
			return out.String()
		}
		byLabel, byKey := draw("Total Cost"), draw("totalCost")
		assert.Equal(t, byLabel, byKey)
		assert.Equal(t, [][]string{{"Metric", "Value"}, {"Total Cost", "$2.50"}}, tableRows(byKey))
	})

	t.Run("nil Keys keeps every label selectable", func(t *testing.T) {
		open := keyed
		open.Keys = nil
		f, out, _ := tableFormatter([]string{"Cost Per Unit"}, false)
		require.NoError(t, f.RenderTable(open, rows))
		require.NoError(t, f.CheckFields())
		assert.Equal(t, [][]string{{"Metric", "Value"}, {"Cost Per Unit", "$4.25"}}, tableRows(out.String()))
	})

	t.Run("Render fills Keys from its data", func(t *testing.T) {
		open := keyed
		open.Keys = nil
		data := map[string]interface{}{"jobType": "review", "totalCost": 2.5,
			"currentBaseline": map[string]interface{}{"costPerUnit": 4.25}}

		f, out, _ := tableFormatter([]string{"costPerUnit"}, false)
		require.NoError(t, f.Render(open, rows, data))
		assert.Empty(t, out.String(), "a nested key selects no row")
		err := f.CheckFields()
		require.Error(t, err)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))

		f, out, _ = tableFormatter([]string{"totalCost"}, false)
		require.NoError(t, f.Render(open, rows, data))
		require.NoError(t, f.CheckFields())
		assert.Equal(t, [][]string{{"Metric", "Value"}, {"Total Cost", "$2.50"}}, tableRows(out.String()))
	})

	t.Run("WithKeysOf reads a typed value's json tags", func(t *testing.T) {
		got := kvDef.WithKeysOf(typedRecord{ID: "1", Name: "n", Secret: "s"})
		assert.Equal(t, []string{"big", "id", "name"}, got.Keys)
		assert.Nil(t, kvDef.Keys, "WithKeysOf returns a copy")
	})

	t.Run("WithKeysOf on a value with no keys leaves no row selectable", func(t *testing.T) {
		for _, data := range []interface{}{nil, "text", 3, []interface{}{}} {
			got := kvDef.WithKeysOf(data)
			require.NotNil(t, got.Keys, "data %v", data)
			assert.Empty(t, got.Keys, "data %v", data)
		}
	})
}

// TestKeyValueRowMatchKeepsKeyColumn proves a key/value table keeps its key
// column whenever a row matched, so a header and a row named together never
// draw an unlabelled value.
func TestKeyValueRowMatchKeepsKeyColumn(t *testing.T) {
	t.Run("a header and a row draw the key column too", func(t *testing.T) {
		f, out, errOut := tableFormatter([]string{"Value", "agingDays"}, false)
		require.NoError(t, f.RenderTable(kvDef, kvRows))
		assert.Equal(t, [][]string{{"Setting", "Value"}, {"agingDays", "7"}}, tableRows(out.String()))
		require.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String())

		def, _, draw := newFieldSelection([]string{"Value", "agingDays"}).filterTable(kvDef, kvRows)
		require.True(t, draw)
		assert.True(t, def.KeyValue, "column 0 was kept, so the narrowed def is still key/value")
	})

	t.Run("a header alone still draws only its column for every row", func(t *testing.T) {
		f, out, _ := tableFormatter([]string{"Value"}, false)
		require.NoError(t, f.RenderTable(kvDef, kvRows))
		assert.Equal(t, [][]string{{"Value"}, {"7"}, {"9"}}, tableRows(out.String()))
		require.NoError(t, f.CheckFields())
	})
}

func TestFieldsSameDataBothModes(t *testing.T) {
	def := TableDef{Headers: []string{"ID", "Name", "Join Policy"}, StatusColumn: -1}
	rows := [][]string{{"1", "First", "OPEN"}}
	data := []map[string]interface{}{{"id": "1", "name": "First", "joinPolicy": "OPEN"}}

	render := func(t *testing.T, fields []string, jsonMode bool) string {
		t.Helper()
		var out, errOut bytes.Buffer
		f := NewWithWriter(&out, &errOut, jsonMode, false)
		f.SetFields(fields)
		require.NoError(t, f.Render(def, rows, data))
		require.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String())
		return out.String()
	}

	upper := []string{"ID", "name"}
	lower := []string{"id", "Name"}
	tableA, tableB := render(t, upper, false), render(t, lower, false)
	jsonA, jsonB := render(t, upper, true), render(t, lower, true)
	assert.Equal(t, tableA, tableB, "the two spellings must draw the same table")
	assert.Equal(t, jsonA, jsonB, "the two spellings must select the same keys")

	headers := tableRows(tableA)[0]
	var decoded []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(jsonA), &decoded))
	require.Len(t, decoded, 1)
	var keys []string
	for k := range decoded[0] {
		keys = append(keys, k)
	}
	require.Len(t, keys, len(headers), "one JSON key per drawn column")
	normHeaders := make(map[string]bool)
	for _, h := range headers {
		normHeaders[normalizeField(h)] = true
	}
	for _, k := range keys {
		assert.True(t, normHeaders[normalizeField(k)], "key %q has no matching column in %v", k, headers)
	}

	assert.Equal(t, [][]string{{"Join Policy"}, {"OPEN"}}, tableRows(render(t, []string{"join-policy"}, false)))
	assert.JSONEq(t, `[{"joinPolicy":"OPEN"}]`, render(t, []string{"join-policy"}, true))
}

func TestSelectsAny(t *testing.T) {
	def := TableDef{Headers: []string{"ID", "Name"}, StatusColumn: -1}
	rows := [][]string{{"1", "First"}}

	t.Run("true with no selection", func(t *testing.T) {
		f, _, _ := tableFormatter(nil, false)
		assert.True(t, f.SelectsAny(def, rows))
	})

	t.Run("true when a header matches", func(t *testing.T) {
		f, _, _ := tableFormatter([]string{"name"}, false)
		assert.True(t, f.SelectsAny(def, rows))
	})

	t.Run("true when a key/value row matches", func(t *testing.T) {
		f, _, _ := tableFormatter([]string{"rottingDays"}, false)
		assert.True(t, f.SelectsAny(kvDef, kvRows))
	})

	t.Run("false on a miss", func(t *testing.T) {
		f, _, _ := tableFormatter([]string{"zzz"}, false)
		assert.False(t, f.SelectsAny(def, rows))
		assert.False(t, f.SelectsAny(kvDef, kvRows))
	})

	t.Run("nil rows judge the headers alone", func(t *testing.T) {
		f, _, _ := tableFormatter([]string{"agingDays"}, false)
		assert.False(t, f.SelectsAny(kvDef, nil))
		f, _, _ = tableFormatter([]string{"Value"}, false)
		assert.True(t, f.SelectsAny(kvDef, nil))
	})

	t.Run("records matches and draws nothing", func(t *testing.T) {
		f, out, errOut := tableFormatter([]string{"Name", "Other"}, false)
		assert.True(t, f.SelectsAny(def, rows))
		assert.Empty(t, out.String(), "SelectsAny must not draw")
		require.NoError(t, f.RenderTable(TableDef{Headers: []string{"Other"}, StatusColumn: -1}, [][]string{{"x"}}))
		require.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String(), "a name only SelectsAny saw still counts as matched")
	})
}

// TestNarrowing proves Narrowing is true only while a --fields list is in
// effect and has not fallen back to the full output, which happens after a
// change once no requested name has matched.
func TestNarrowing(t *testing.T) {
	newFormatter := func() *Formatter {
		var out, errOut bytes.Buffer
		return NewWithWriter(&out, &errOut, false, false)
	}
	section := Section{
		Def:  TableDef{Headers: []string{"ID", "Name"}, StatusColumn: -1},
		Rows: [][]string{{"r1", "Budget"}},
	}

	t.Run("false with no SetFields call", func(t *testing.T) {
		assert.False(t, newFormatter().Narrowing())
	})

	cases := []struct {
		name   string
		fields []string
		want   bool
	}{
		{"false for a nil list", nil, false},
		{"false for an empty list", []string{}, false},
		{"false for a list of blank names", []string{" ", ","}, false},
		{"true for a list naming a field", []string{"filters"}, true},
		{"true for a list naming an unknown field", []string{"zzz"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFormatter()
			f.SetFields(tc.fields)
			assert.Equal(t, tc.want, f.Narrowing())
		})
	}

	t.Run("false after a change once no name has matched", func(t *testing.T) {
		f := newFormatter()
		f.SetFields([]string{"zzz"})
		f.MarkChanged()
		drawn := f.SelectSections(section)
		require.Equal(t, []bool{true}, drawn, "the full output is drawn after a change")
		assert.False(t, f.Narrowing())
	})

	t.Run("true after a change when a name matched", func(t *testing.T) {
		f := newFormatter()
		f.SetFields([]string{"name"})
		f.MarkChanged()
		drawn := f.SelectSections(section)
		require.Equal(t, []bool{true}, drawn)
		assert.True(t, f.Narrowing())
	})

	t.Run("false after a change with no selection", func(t *testing.T) {
		f := newFormatter()
		f.MarkChanged()
		assert.False(t, f.Narrowing())
	})
}

func TestNormalizeField(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"ID", "id"},
		{"id", "id"},
		{"Id", "id"},
		{"Join Policy", "joinpolicy"},
		{"join-policy", "joinpolicy"},
		{"joinPolicy", "joinpolicy"},
		{"JOINPOLICY", "joinpolicy"},
		{"join_policy", "joinpolicy"},
		{"organization.label", "organizationlabel"},
		{"Rotting (assisted)", "rottingassisted"},
		{".", ""},
		{"Größe", "größe"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, normalizeField(c.in), "normalizeField(%q)", c.in)
	}
}

// jsonFormatter returns a JSON-mode formatter with the given --fields list
// (nil sets none) and its stdout and stderr buffers.
func jsonFormatter(fields []string, quiet bool) (*Formatter, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	f := NewWithWriter(&out, &errOut, true, quiet)
	if fields != nil {
		f.SetFields(fields)
	}
	return f, &out, &errOut
}

// renderSelected renders data through RenderJSON with fields set and returns
// what was written to stdout.
func renderSelected(t *testing.T, fields []string, data interface{}) string {
	t.Helper()
	f, out, _ := jsonFormatter(fields, false)
	require.NoError(t, f.RenderJSON(data))
	return out.String()
}

// typedRecord is a typed response value, the shape a command decodes into a
// struct rather than a map.
type typedRecord struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Big    int64  `json:"big"`
	Secret string `json:"-"`
}

func TestRenderJSONFilters(t *testing.T) {
	t.Run("map keeps selected keys under server spelling", func(t *testing.T) {
		got := renderSelected(t, []string{"ID", "name"},
			map[string]interface{}{"id": "a", "Name": "n", "status": "s"})
		assert.JSONEq(t, `{"id":"a","Name":"n"}`, got)
	})

	t.Run("list of maps filters every item and invents no null", func(t *testing.T) {
		got := renderSelected(t, []string{"id", "name"}, []map[string]interface{}{
			{"id": "1", "name": "a", "x": 1},
			{"id": "2", "x": 2},
		})
		assert.JSONEq(t, `[{"id":"1","name":"a"},{"id":"2"}]`, got)
	})

	t.Run("list of interfaces filters maps and keeps other items", func(t *testing.T) {
		got := renderSelected(t, []string{"id"}, []interface{}{
			map[string]interface{}{"id": "1", "x": 1},
			"str",
			3,
		})
		assert.JSONEq(t, `[{"id":"1"},"str",3]`, got)
	})

	t.Run("adjacent spellings select one key", func(t *testing.T) {
		f, out, errOut := jsonFormatter([]string{"id", "ID"}, false)
		require.NoError(t, f.RenderJSON(map[string]interface{}{"id": "a", "b": 1}))
		assert.JSONEq(t, `{"id":"a"}`, out.String())
		require.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String(), "a repeated spelling is not an unmatched name")
	})

	t.Run("keys that normalise alike are both kept", func(t *testing.T) {
		got := renderSelected(t, []string{"teamid"},
			map[string]interface{}{"teamId": "a", "team_id": "b", "other": 1})
		assert.JSONEq(t, `{"teamId":"a","team_id":"b"}`, got)
	})

	t.Run("typed struct round-trips with exact numbers and no hidden field", func(t *testing.T) {
		rec := typedRecord{ID: "r1", Name: "n", Big: 9007199254740993, Secret: "hidden-value"}
		got := renderSelected(t, []string{"big", "name"}, rec)
		assert.JSONEq(t, `{"big":9007199254740993,"name":"n"}`, got)
		assert.Contains(t, got, "9007199254740993", "the number must survive byte-exact")
		assert.NotContains(t, got, "hidden-value")
		assert.NotContains(t, got, `"id"`)
	})

	t.Run("pointer to struct is filtered the same way", func(t *testing.T) {
		rec := &typedRecord{ID: "r1", Name: "n", Big: 9007199254740993, Secret: "hidden-value"}
		got := renderSelected(t, []string{"big", "name"}, rec)
		assert.JSONEq(t, `{"big":9007199254740993,"name":"n"}`, got)
		assert.Contains(t, got, "9007199254740993")
		assert.NotContains(t, got, "hidden-value")
	})

	t.Run("typed list of structs is filtered per item", func(t *testing.T) {
		got := renderSelected(t, []string{"id"}, []typedRecord{{ID: "a"}, {ID: "b"}})
		assert.JSONEq(t, `[{"id":"a"},{"id":"b"}]`, got)
	})

	t.Run("pass-through shapes encode exactly as unselected", func(t *testing.T) {
		for _, data := range []interface{}{
			"hello", 5, nil, []interface{}{}, []string{"a"}, map[string]interface{}{},
		} {
			plain, plainOut, _ := jsonFormatter(nil, false)
			require.NoError(t, plain.RenderJSON(data))

			f, out, errOut := jsonFormatter([]string{"zzz"}, false)
			require.NoError(t, f.RenderJSON(data))
			assert.Equal(t, plainOut.String(), out.String(), "data %#v", data)
			require.NoError(t, f.CheckFields(), "data %#v must not be judged", data)
			assert.Empty(t, errOut.String(), "data %#v must not be judged", data)
		}
	})

	t.Run("order of names does not change output", func(t *testing.T) {
		data := map[string]interface{}{"name": "n", "id": "i", "extra": 1}
		a := renderSelected(t, []string{"name", "id"}, data)
		b := renderSelected(t, []string{"id", "name"}, data)
		assert.Equal(t, a, b)
		rec := typedRecord{ID: "i", Name: "n"}
		assert.Equal(t,
			renderSelected(t, []string{"name", "id"}, rec),
			renderSelected(t, []string{"id", "name"}, rec))
	})

	t.Run("zero match writes nothing", func(t *testing.T) {
		assert.Empty(t, renderSelected(t, []string{"zzz"}, map[string]interface{}{"a": 1}))
		assert.Empty(t, renderSelected(t, []string{"zzz"}, typedRecord{ID: "a"}))
	})

	t.Run("empty lists apply no selection", func(t *testing.T) {
		data := map[string]interface{}{"a": 1, "b": 2}
		for _, fields := range [][]string{
			{""},
			strings.Split(",", ","),
			{",", " "},
			{" , "},
		} {
			f, out, errOut := jsonFormatter(fields, false)
			require.NoError(t, f.RenderJSON(data))
			assert.JSONEq(t, `{"a":1,"b":2}`, out.String(), "fields %q", fields)
			require.NoError(t, f.CheckFields(), "fields %q", fields)
			assert.Empty(t, errOut.String(), "fields %q", fields)
		}
	})

	t.Run("single-element list is filtered", func(t *testing.T) {
		got := renderSelected(t, []string{"a"}, map[string]interface{}{"a": 1, "b": 2})
		assert.JSONEq(t, `{"a":1}`, got)
	})
}

func TestCheckFields(t *testing.T) {
	const prefix = "--fields matched no column or key in this output: "
	const suffix = ". Nested paths such as organization.label are not supported."

	t.Run("nil without a selection", func(t *testing.T) {
		f, _, _ := jsonFormatter(nil, false)
		require.NoError(t, f.RenderJSON(map[string]interface{}{"a": 1}))
		assert.NoError(t, f.CheckFields())
	})

	t.Run("nil when only pass-through shapes rendered", func(t *testing.T) {
		f, _, errOut := jsonFormatter([]string{"zzz"}, false)
		require.NoError(t, f.RenderJSON("text"))
		require.NoError(t, f.RenderJSON([]interface{}{}))
		assert.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String())
	})

	t.Run("partial miss warns per name in typed order", func(t *testing.T) {
		f, _, errOut := jsonFormatter([]string{"zzz", "id", "yyy"}, false)
		require.NoError(t, f.RenderJSON(map[string]interface{}{"id": 1, "x": 2}))
		require.NoError(t, f.CheckFields())
		assert.Equal(t,
			"Warning: --fields: \"zzz\" matched no column or key in this output.\n"+
				"Warning: --fields: \"yyy\" matched no column or key in this output.\n",
			errOut.String())
	})

	t.Run("partial miss under quiet writes nothing", func(t *testing.T) {
		f, _, errOut := jsonFormatter([]string{"zzz", "id"}, true)
		require.NoError(t, f.RenderJSON(map[string]interface{}{"id": 1}))
		require.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String())
	})

	t.Run("total miss is a validation error", func(t *testing.T) {
		f, out, _ := jsonFormatter([]string{"Foo", "Bar"}, false)
		require.NoError(t, f.RenderJSON(map[string]interface{}{"b": 2, "a": 1}))
		assert.Empty(t, out.String())
		err := f.CheckFields()
		var ve *apierrors.ValidationError
		require.True(t, errors.As(err, &ve), "got %T", err)
		assert.Equal(t, prefix+`"Foo", "Bar". Available: a, b`+suffix, ve.Message)
		assert.Equal(t, apierrors.ExitValidation, apierrors.ExitCodeFor(err))
	})

	t.Run("total miss under quiet is still an error", func(t *testing.T) {
		f, _, _ := jsonFormatter([]string{"Foo"}, true)
		require.NoError(t, f.RenderJSON(map[string]interface{}{"a": 1}))
		assert.Error(t, f.CheckFields())
	})

	t.Run("available list is capped", func(t *testing.T) {
		data := make(map[string]interface{})
		for i := 0; i < 25; i++ {
			data[fmt.Sprintf("k%02d", i)] = i
		}
		f, _, _ := jsonFormatter([]string{"zzz"}, false)
		require.NoError(t, f.RenderJSON(data))
		err := f.CheckFields()
		require.Error(t, err)
		var listed []string
		for i := 0; i < 20; i++ {
			listed = append(listed, fmt.Sprintf("k%02d", i))
		}
		assert.Equal(t,
			prefix+`"zzz". Available: `+strings.Join(listed, ", ")+", and 5 more"+suffix,
			err.Error())
	})

	t.Run("server key control bytes are removed", func(t *testing.T) {
		f, _, _ := jsonFormatter([]string{"zzz"}, false)
		require.NoError(t, f.RenderJSON(map[string]interface{}{"bad\x1b[31mkey\nx": 1}))
		err := f.CheckFields()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "bad[31mkeyx")
		assert.NotContains(t, err.Error(), "\x1b")
		assert.NotContains(t, err.Error(), "\n")
	})

	t.Run("user name control bytes are quoted", func(t *testing.T) {
		f, _, _ := jsonFormatter([]string{"\x1bevil"}, false)
		require.NoError(t, f.RenderJSON(map[string]interface{}{"a": 1}))
		err := f.CheckFields()
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"\x1bevil"`)
		assert.NotContains(t, err.Error(), "\x1b")
	})

	t.Run("name with empty normal form is reported", func(t *testing.T) {
		f, _, errOut := jsonFormatter([]string{".", "a"}, false)
		require.NoError(t, f.RenderJSON(map[string]interface{}{"a": 1}))
		require.NoError(t, f.CheckFields())
		assert.Equal(t, "Warning: --fields: \".\" matched no column or key in this output.\n", errOut.String())
	})
}

func TestRenderJSONUnfiltered(t *testing.T) {
	f, out, errOut := jsonFormatter([]string{"x"}, false)
	require.NoError(t, f.RenderJSONUnfiltered(map[string]interface{}{"a": 1, "b": 2}))
	assert.JSONEq(t, `{"a":1,"b":2}`, out.String())
	assert.NoError(t, f.CheckFields())
	assert.Empty(t, errOut.String())
}

// changeDoc is a created document as a create command renders it.
func changeDoc() map[string]interface{} {
	return map[string]interface{}{"id": "src-1", "name": "n", "type": "API", "big": json.Number("12345678901234567890")}
}

func TestRenderJSONAfterChangeShowsFullOutput(t *testing.T) {
	unselected, want, _ := jsonFormatter(nil, false)
	require.NoError(t, unselected.RenderJSON(changeDoc()))

	t.Run("total miss after a change writes the whole value", func(t *testing.T) {
		f, out, _ := jsonFormatter([]string{"zzz"}, false)
		f.MarkChanged()
		require.NoError(t, f.RenderJSON(changeDoc()))
		assert.Equal(t, want.String(), out.String(), "the full output must equal a run with no --fields, byte for byte")
	})

	t.Run("total miss without a change writes nothing", func(t *testing.T) {
		f, out, _ := jsonFormatter([]string{"zzz"}, false)
		require.NoError(t, f.RenderJSON(changeDoc()))
		assert.Empty(t, out.String())
	})

	t.Run("a match after a change still narrows", func(t *testing.T) {
		f, out, _ := jsonFormatter([]string{"id"}, false)
		f.MarkChanged()
		require.NoError(t, f.RenderJSON(changeDoc()))
		assert.JSONEq(t, `{"id":"src-1"}`, out.String())
	})

	t.Run("MarkChanged with no selection is a no-op", func(t *testing.T) {
		f, out, _ := jsonFormatter(nil, false)
		f.MarkChanged()
		require.NoError(t, f.RenderJSON(changeDoc()))
		assert.Equal(t, want.String(), out.String())
		assert.NoError(t, f.CheckFields())
	})
}

func TestCheckFieldsAfterChangeWarns(t *testing.T) {
	t.Run("total miss after a change warns and succeeds", func(t *testing.T) {
		f, _, errOut := jsonFormatter([]string{"zzz"}, false)
		f.MarkChanged()
		require.NoError(t, f.RenderJSON(changeDoc()))
		require.NoError(t, f.CheckFields())
		lines := strings.Split(strings.TrimRight(errOut.String(), "\n"), "\n")
		require.Len(t, lines, 1, "stderr: %q", errOut.String())
		assert.True(t, strings.HasPrefix(lines[0], `Warning: --fields matched no column or key in this output: "zzz". Available: big, id, name, type.`), lines[0])
		assert.True(t, strings.HasSuffix(lines[0], fieldsChangeMadeNote), lines[0])
	})

	t.Run("quiet writes nothing", func(t *testing.T) {
		f, _, errOut := jsonFormatter([]string{"zzz"}, true)
		f.MarkChanged()
		require.NoError(t, f.RenderJSON(changeDoc()))
		require.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String())
	})

	t.Run("without a change it is a validation error", func(t *testing.T) {
		f, _, errOut := jsonFormatter([]string{"zzz"}, false)
		require.NoError(t, f.RenderJSON(changeDoc()))
		err := f.CheckFields()
		var ve *apierrors.ValidationError
		require.True(t, errors.As(err, &ve), "got %T", err)
		assert.Equal(t, 4, apierrors.ExitCodeFor(err))
		assert.Empty(t, errOut.String())
	})

	t.Run("a partial miss after a change warns per name", func(t *testing.T) {
		f, _, errOut := jsonFormatter([]string{"id", "zzz"}, false)
		f.MarkChanged()
		require.NoError(t, f.RenderJSON(changeDoc()))
		require.NoError(t, f.CheckFields())
		assert.Equal(t, "Warning: --fields: \"zzz\" matched no column or key in this output.\n", errOut.String())
	})
}

// changeTableDef and changeTableRows are a created source as a table.
var (
	changeTableDef  = TableDef{Headers: []string{"ID", "Name", "Type"}, StatusColumn: -1}
	changeTableRows = [][]string{{"src-1", "n", "API"}}
)

func TestRenderTableAfterChangeShowsFullTable(t *testing.T) {
	t.Run("total miss after a change draws every column", func(t *testing.T) {
		f, out, errOut := tableFormatter([]string{"zzz"}, false)
		f.MarkChanged()
		require.NoError(t, f.RenderTable(changeTableDef, changeTableRows))
		assert.Equal(t, [][]string{{"ID", "Name", "Type"}, {"src-1", "n", "API"}}, tableRows(out.String()))
		require.NoError(t, f.CheckFields())
		assert.Contains(t, errOut.String(), fieldsChangeMadeNote)
	})

	t.Run("a partial match after a change narrows", func(t *testing.T) {
		f, out, _ := tableFormatter([]string{"name", "zzz"}, false)
		f.MarkChanged()
		require.NoError(t, f.RenderTable(changeTableDef, changeTableRows))
		assert.Equal(t, [][]string{{"Name"}, {"n"}}, tableRows(out.String()))
		require.NoError(t, f.CheckFields())
	})

	t.Run("quiet draws nothing and succeeds", func(t *testing.T) {
		f, out, errOut := tableFormatter([]string{"zzz"}, true)
		f.MarkChanged()
		require.NoError(t, f.RenderTable(changeTableDef, changeTableRows))
		assert.Empty(t, out.String())
		require.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String())
	})

	t.Run("SelectsAny reports the full draw", func(t *testing.T) {
		f, _, _ := tableFormatter([]string{"zzz"}, false)
		f.MarkChanged()
		assert.True(t, f.SelectsAny(changeTableDef, changeTableRows))
	})
}

func TestSelectSections(t *testing.T) {
	first := Section{Def: TableDef{Headers: []string{"Metric", "Unit"}, StatusColumn: -1}, Rows: [][]string{{"tokens", "1k"}}}
	second := Section{Def: TableDef{Headers: []string{"Dimension", "Values"}, StatusColumn: -1}, Rows: [][]string{{"model", "3"}}}
	empty := Section{Def: TableDef{Headers: []string{"Baseline", "Amount"}, StatusColumn: -1}}

	t.Run("no selection draws every section", func(t *testing.T) {
		f, _, _ := tableFormatter(nil, false)
		assert.Equal(t, []bool{true, true, true}, f.SelectSections(first, second, empty))
	})

	t.Run("a partial match draws only the matching sections", func(t *testing.T) {
		f, _, _ := tableFormatter([]string{"values"}, false)
		assert.Equal(t, []bool{false, true, false}, f.SelectSections(first, second, empty))
		require.NoError(t, f.CheckFields())
	})

	t.Run("a partial match after a change still draws only the matching sections", func(t *testing.T) {
		f, _, _ := tableFormatter([]string{"values"}, false)
		f.MarkChanged()
		assert.Equal(t, []bool{false, true, false}, f.SelectSections(first, second, empty),
			"a section before the match must not be drawn whole")
	})

	t.Run("a total miss on a read draws nothing and refuses", func(t *testing.T) {
		f, _, _ := tableFormatter([]string{"zzz"}, false)
		assert.Equal(t, []bool{false, false, false}, f.SelectSections(first, second, empty))
		err := f.CheckFields()
		var ve *apierrors.ValidationError
		require.True(t, errors.As(err, &ve), "got %T", err)
		assert.Equal(t, 4, apierrors.ExitCodeFor(err))
		assert.Contains(t, ve.Message, "Baseline", "every section's names must be listed")
	})

	t.Run("a total miss after a change draws every section whole", func(t *testing.T) {
		f, out, _ := tableFormatter([]string{"zzz"}, false)
		f.MarkChanged()
		sections := []Section{first, second}
		draw := f.SelectSections(sections...)
		assert.Equal(t, []bool{true, true}, draw)
		for i, s := range sections {
			if draw[i] {
				require.NoError(t, f.RenderTable(s.Def, s.Rows))
			}
		}
		assert.Equal(t, [][]string{{"Metric", "Unit"}, {"tokens", "1k"}, {"Dimension", "Values"}, {"model", "3"}},
			tableRows(out.String()))
		require.NoError(t, f.CheckFields())
	})
}

// TestCheckFieldsNotesDryRunPreview proves a dry-run preview tells the user,
// once, that --fields does not apply to it, and that the note never turns the
// preview into a refusal.
func TestCheckFieldsNotesDryRunPreview(t *testing.T) {
	t.Run("a selection on a preview writes the note once", func(t *testing.T) {
		f, _, errOut := jsonFormatter([]string{"zzz"}, false)
		f.MarkPreview()
		require.NoError(t, f.RenderJSONUnfiltered(changeDoc()))
		require.NoError(t, f.CheckFields())
		assert.Equal(t, fieldsPreviewNote+"\n", errOut.String())
	})

	t.Run("quiet writes nothing", func(t *testing.T) {
		f, _, errOut := jsonFormatter([]string{"zzz"}, true)
		f.MarkPreview()
		require.NoError(t, f.RenderJSONUnfiltered(changeDoc()))
		require.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String())
	})

	t.Run("without a selection MarkPreview is a no-op", func(t *testing.T) {
		f, _, errOut := jsonFormatter(nil, false)
		f.MarkPreview()
		require.NoError(t, f.RenderJSONUnfiltered(changeDoc()))
		require.NoError(t, f.CheckFields())
		assert.Empty(t, errOut.String())
	})
}
