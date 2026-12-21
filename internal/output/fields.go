package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"

	apierrors "github.com/revenium/revenium-cli/internal/errors"
)

// maxListedFieldNames caps how many available names the no-match error lists.
const maxListedFieldNames = 20

// fieldsChangeMadeNote ends the no-match warning written after a change, in
// place of the error a read would return.
const fieldsChangeMadeNote = "The change was already made, so the full output is shown."

// fieldsPreviewNote is written once to stderr when a dry-run preview was
// printed with a --fields list set.
const fieldsPreviewNote = "Warning: --fields is not applied to a dry-run preview; the real run applies it to the command's output."

// normalizeField reduces a --fields name, a column header or a response key to
// the form every match compares: Unicode letters and digits, lowercased, with
// every other rune dropped. `Join Policy`, `join-policy`, `joinPolicy` and
// `JOINPOLICY` all become `joinpolicy`.
func normalizeField(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// fieldSelection is the --fields list for one invocation, plus what every
// render so far has matched. One selection judges every render, so a name
// that matched in any of them counts as matched.
type fieldSelection struct {
	names   []string        // as typed, trimmed, non-empty, in order
	norm    []string        // normalizeField(names[i])
	index   map[string]int  // non-empty normalised form -> position in names
	matched []bool          // names[i] matched in some render
	checked bool            // at least one render had selectable keys
	avail   map[string]bool // names seen in judged renders, already sanitised
	// changed records that a request that can change something was sent, or a
	// file was written, during this invocation.
	changed bool
	// preview records that a dry-run preview was printed, which --fields
	// never narrows.
	preview bool
}

// anyMatched reports whether any requested name matched in some render.
func (s *fieldSelection) anyMatched() bool {
	for _, m := range s.matched {
		if m {
			return true
		}
	}
	return false
}

// fullOutputAfterChange reports whether a render that matches nothing must
// show the command's full output instead of nothing. After a change, it does,
// so the result of the change is never withheld.
func (s *fieldSelection) fullOutputAfterChange() bool {
	return s.changed && !s.anyMatched()
}

// noMatchMessage describes a selection none of whose names matched: the names
// as typed, quoted, and the sorted, sanitised names that were available.
func (s *fieldSelection) noMatchMessage() string {
	quoted := make([]string, len(s.names))
	for i, n := range s.names {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	avail := make([]string, 0, len(s.avail))
	for n := range s.avail {
		avail = append(avail, n)
	}
	sort.Strings(avail)
	listed := strings.Join(avail, ", ")
	if len(avail) > maxListedFieldNames {
		listed = strings.Join(avail[:maxListedFieldNames], ", ") +
			fmt.Sprintf(", and %d more", len(avail)-maxListedFieldNames)
	}
	return "--fields matched no column or key in this output: " +
		strings.Join(quoted, ", ") + ". Available: " + listed +
		". Nested paths such as organization.label are not supported."
}

// newFieldSelection builds the selection from the raw comma-split list. Each
// entry is trimmed of spaces and stray commas, and empty entries are dropped,
// so a list of only commas and spaces applies no selection. A later entry whose
// normalised form repeats an earlier one is dropped, so the first spelling
// wins. An entry whose normalised form is empty is kept, can never match, and
// is reported like any other unmatched name. It returns nil when no entry
// remains, which applies no selection at all.
func newFieldSelection(raw []string) *fieldSelection {
	s := &fieldSelection{
		index: make(map[string]int),
		avail: make(map[string]bool),
	}
	for _, r := range raw {
		name := strings.TrimFunc(r, isListSeparator)
		if name == "" {
			continue
		}
		n := normalizeField(name)
		if n != "" {
			if _, dup := s.index[n]; dup {
				continue
			}
			s.index[n] = len(s.names)
		}
		s.names = append(s.names, name)
		s.norm = append(s.norm, n)
	}
	if len(s.names) == 0 {
		return nil
	}
	s.matched = make([]bool, len(s.names))
	return s
}

// isListSeparator reports whether r is padding around a --fields entry: white
// space, or a comma left over from the split.
func isListSeparator(r rune) bool {
	return r == ',' || unicode.IsSpace(r)
}

// note records name as available in this output and reports whether a
// requested name selects it, marking that request as matched.
func (s *fieldSelection) note(name string) bool {
	s.avail[apierrors.SanitizeHeaderValue(name)] = true
	i, ok := s.index[normalizeField(name)]
	if !ok {
		return false
	}
	s.matched[i] = true
	return true
}

// keep notes every candidate key and returns the set the selection keeps.
func (s *fieldSelection) keep(candidates map[string]bool) map[string]bool {
	kept := make(map[string]bool)
	for k := range candidates {
		if s.note(k) {
			kept[k] = true
		}
	}
	return kept
}

// pick returns a new map holding only m's kept keys, under m's own spelling.
// A kept key absent from m stays absent; no null is invented.
func pick(m map[string]interface{}, kept map[string]bool) map[string]interface{} {
	out := make(map[string]interface{}, len(kept))
	for k, v := range m {
		if kept[k] {
			out[k] = v
		}
	}
	return out
}

// filterJSON narrows data to the selected top-level keys. It returns the value
// to encode and whether to write anything at all: false means the value had
// selectable keys and none of them was selected, so nothing may be written.
// A value with no keys to select (an empty list, a list with no objects) is
// returned unchanged and is not judged.
//
// Maps and lists of maps are filtered directly. Scalars and null pass through.
// Any other value (a struct, a pointer to one, a typed slice or map) is first
// converted by a JSON round-trip that keeps every number literal exact, so it
// is judged by the keys its own json tags produce; a field tagged json:"-"
// never appears. When that conversion fails, the original value is returned
// so encoding reports the same error it would have without a selection.
func (s *fieldSelection) filterJSON(data interface{}) (interface{}, bool) {
	v, ok := jsonValue(data)
	if !ok {
		return data, true
	}
	return s.filterValue(v, data)
}

// jsonValue returns data in the generic form a selection judges. Maps, lists
// of maps, generic lists, scalars and null are returned as they are. Any other
// value (a struct, a pointer to one, a typed slice or map) is converted by a
// JSON round-trip that keeps every number literal exact, so its keys are the
// ones its own json tags produce. ok is false when that conversion fails.
func jsonValue(data interface{}) (interface{}, bool) {
	switch data.(type) {
	case map[string]interface{}, []map[string]interface{}, []interface{},
		nil, string, bool, json.Number,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, uintptr,
		float32, float64:
		return data, true
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var decoded interface{}
	if err := dec.Decode(&decoded); err != nil {
		return nil, false
	}
	return decoded, true
}

// topLevelKeys returns, sorted, the keys --json would let a selection choose
// from in data: a map's keys, the union of a list's item keys, or the keys a
// converted value's json tags produce. Null, scalars and a failed conversion
// give an empty, non-nil slice.
func topLevelKeys(data interface{}) []string {
	keys := []string{}
	v, ok := jsonValue(data)
	if !ok {
		return keys
	}
	for k := range candidateKeys(v) {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// filterValue filters v, a map or a list. When v has no selectable keys it
// returns orig unchanged and leaves the selection unjudged.
func (s *fieldSelection) filterValue(v, orig interface{}) (interface{}, bool) {
	candidates := candidateKeys(v)
	if len(candidates) == 0 {
		return orig, true
	}
	s.checked = true
	kept := s.keep(candidates)
	if len(kept) == 0 {
		return nil, false
	}
	switch t := v.(type) {
	case map[string]interface{}:
		return pick(t, kept), true
	case []map[string]interface{}:
		out := make([]map[string]interface{}, len(t))
		for i, item := range t {
			out[i] = pick(item, kept)
		}
		return out, true
	case []interface{}:
		out := make([]interface{}, len(t))
		for i, item := range t {
			if m, ok := item.(map[string]interface{}); ok {
				out[i] = pick(m, kept)
			} else {
				out[i] = item
			}
		}
		return out, true
	}
	return orig, true
}

// candidateKeys returns the keys a selection may choose from: a map's keys,
// or the union of the keys of every object in a list.
func candidateKeys(v interface{}) map[string]bool {
	candidates := make(map[string]bool)
	switch t := v.(type) {
	case map[string]interface{}:
		for k := range t {
			candidates[k] = true
		}
	case []map[string]interface{}:
		for _, item := range t {
			for k := range item {
				candidates[k] = true
			}
		}
	case []interface{}:
		for _, item := range t {
			if m, ok := item.(map[string]interface{}); ok {
				for k := range m {
					candidates[k] = true
				}
			}
		}
	}
	return candidates
}

// filterTable narrows a table to the selected columns and, for a key/value
// table, the selected rows. It returns the def and rows to draw and whether to
// draw anything at all: false means the table had headers and nothing in it
// was selected, so nothing may be drawn.
//
// A def with no headers has nothing to select and is returned unchanged and
// unjudged. Otherwise every header is noted, so the no-match error can list
// it. When def.KeyValue is set, every row's column-0 cell is noted too, and a
// name matching it selects that row; header matches still select columns, so
// both can apply at once. When def.Keys is set, only rows whose label
// normalises to one of those keys are noted or selectable, so a row drawn from
// a nested object or under a label that is not its key selects nothing. When
// only rows matched, every column is kept; when only columns matched, every
// row is kept. When both matched, column 0 is kept too, so each kept row keeps
// its label.
//
// Selection only drops what the command already built: kept columns stay in
// the table's own order and kept rows in their row order, never the order the
// names were typed. StatusColumn follows its column to the new index, or
// becomes -1 when that column is dropped. KeyValue carries over only when
// column 0 survives. A row shorter than the table gets an empty cell for each
// kept column it lacks.
func (s *fieldSelection) filterTable(def TableDef, rows [][]string) (TableDef, [][]string, bool) {
	if len(def.Headers) == 0 {
		return def, rows, true
	}
	s.checked = true

	var cols []int
	for i, h := range def.Headers {
		if s.note(h) {
			cols = append(cols, i)
		}
	}
	var keptRows [][]string
	if def.KeyValue {
		var keys map[string]bool
		if def.Keys != nil {
			keys = make(map[string]bool, len(def.Keys))
			for _, k := range def.Keys {
				keys[normalizeField(k)] = true
			}
		}
		for _, row := range rows {
			if len(row) == 0 || row[0] == "" {
				continue
			}
			// A label that is not a top-level key of the response is never
			// offered: --json would refuse it, so the table must too.
			if keys != nil && !keys[normalizeField(row[0])] {
				continue
			}
			if s.note(row[0]) {
				keptRows = append(keptRows, row)
			}
		}
	}
	if len(cols) == 0 && len(keptRows) == 0 {
		return def, nil, false
	}
	if len(cols) == 0 {
		for i := range def.Headers {
			cols = append(cols, i)
		}
	} else if len(keptRows) > 0 && cols[0] != 0 {
		// A row match always keeps its label, so a header and a row named
		// together never draw an unlabelled value.
		cols = append([]int{0}, cols...)
	}
	if len(keptRows) > 0 {
		rows = keptRows
	}

	out := TableDef{StatusColumn: -1, KeyValue: def.KeyValue && cols[0] == 0}
	for j, i := range cols {
		if i == def.StatusColumn {
			out.StatusColumn = j
		}
		out.Headers = append(out.Headers, def.Headers[i])
	}

	narrowed := make([][]string, len(rows))
	for r, row := range rows {
		cells := make([]string, len(cols))
		for j, i := range cols {
			if i < len(row) {
				cells[j] = row[i]
			}
		}
		narrowed[r] = cells
	}
	return out, narrowed, true
}

// SelectsAny reports whether RenderTable would draw anything for def and rows.
// It is true when no selection is set, and after a change when no name has
// matched, since RenderTable then draws the table whole. A command that prints
// a heading above a table calls it first, so a heading never prints over a
// section the selection emptied. It judges one section at a time, so a command
// that prints several sections uses SelectSections.
//
// It records matches and available names exactly as RenderTable does, so a
// name that selects a section counts as matched even if that section is never
// drawn. Recording the same table again in RenderTable is harmless, because
// matches are a set. A section whose body is an empty-state sentence rather
// than a table passes nil rows, so only its headers are judged.
func (f *Formatter) SelectsAny(def TableDef, rows [][]string) bool {
	if f.sel == nil {
		return true
	}
	_, _, draw := f.sel.filterTable(def, rows)
	return draw || f.sel.fullOutputAfterChange()
}

// Narrowing reports whether a --fields list is narrowing this invocation's
// output. It is false with no list, and false once a change has been made and
// no requested name has matched, because the full output is then shown as with
// no list. A renderer calls it after that render's SelectSections or
// SelectsAny, so the render's matches are already recorded.
func (f *Formatter) Narrowing() bool {
	return f.sel != nil && !f.sel.fullOutputAfterChange()
}

// MarkChanged records that this invocation has changed something. The API
// client calls it before each request that can change something on the
// server, and a command that changes something locally (writes a file) calls
// it itself. From then on --fields can only warn: a list that matches nothing
// shows the full output and CheckFields returns nil.
func (f *Formatter) MarkChanged() {
	if f.sel == nil {
		return
	}
	f.sel.changed = true
}

// MarkPreview records that this invocation printed a dry-run preview, which is
// shown whole whatever --fields names. CheckFields then writes
// fieldsPreviewNote to stderr, unless quiet, so the user knows the real run
// applies the list. Without a selection it does nothing.
func (f *Formatter) MarkPreview() {
	if f.sel == nil {
		return
	}
	f.sel.preview = true
}

// Section is one table of a render that prints several, as SelectSections
// judges it.
type Section struct {
	Def  TableDef
	Rows [][]string
}

// SelectSections reports, per section, whether to draw it. With no selection
// every section is drawn.
//
// It judges every section before deciding anything, so every match and every
// available name is recorded first, and a section that matches nothing is
// never drawn just because it came before one that matches. When some section
// matches, only the matching sections are drawn. When none does, every section
// is drawn after a change, so the change's result is shown whole, and none is
// drawn otherwise, leaving the verdict to CheckFields. A section whose body is
// an empty-state sentence rather than a table passes nil rows, so only its
// headers are judged.
func (f *Formatter) SelectSections(sections ...Section) []bool {
	out := make([]bool, len(sections))
	if f.sel == nil {
		for i := range out {
			out[i] = true
		}
		return out
	}
	anyDraw := false
	for i, sec := range sections {
		_, _, out[i] = f.sel.filterTable(sec.Def, sec.Rows)
		anyDraw = anyDraw || out[i]
	}
	if anyDraw {
		return out
	}
	all := f.sel.fullOutputAfterChange()
	for i := range out {
		out[i] = all
	}
	return out
}

// CheckFields takes the --fields verdict for the whole invocation. cmd.Execute
// calls it once, after the pager closes, so the lines it writes are readable.
// A test that runs a command's own Execute rather than cmd.Execute must call
// it itself, or it never sees the verdict.
//
// After a dry-run preview it first writes fieldsPreviewNote to stderr, unless
// quiet. It returns nil when no selection is set or when no render had
// selectable keys. When no requested name matched anything and nothing was
// changed, it returns a *apierrors.ValidationError naming what was available. When no
// name matched but a change was made, the full output has already been shown,
// so it writes one warning saying so to stderr, unless quiet, and returns nil.
// Otherwise it writes one warning line per unmatched name to stderr, unless
// quiet, and returns nil.
func (f *Formatter) CheckFields() error {
	s := f.sel
	if s == nil {
		return nil
	}
	if s.preview && !f.quiet {
		fmt.Fprintln(f.errWriter, fieldsPreviewNote)
	}
	if !s.checked {
		return nil
	}
	if !s.anyMatched() {
		if !s.changed {
			return &apierrors.ValidationError{Message: s.noMatchMessage()}
		}
		if !f.quiet {
			fmt.Fprintf(f.errWriter, "Warning: %s %s\n", s.noMatchMessage(), fieldsChangeMadeNote)
		}
		return nil
	}
	if f.quiet {
		return nil
	}
	for i, n := range s.names {
		if !s.matched[i] {
			fmt.Fprintf(f.errWriter, "Warning: --fields: %q matched no column or key in this output.\n", n)
		}
	}
	return nil
}
