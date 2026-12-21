package output

import (
	"fmt"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
)

// TableDef defines the structure for a table to be rendered.
type TableDef struct {
	// Headers are the column header strings.
	Headers []string
	// StatusColumn is the index of the status column for color styling.
	// Set to -1 if no status column exists.
	StatusColumn int
	// KeyValue marks a two-column key/value table whose column 0 names a
	// response key or a label for one. --fields names that match a row's
	// column-0 cell select that row; header matches still select columns.
	KeyValue bool
	// Keys are the top-level keys of the response a KeyValue table is drawn
	// from. When set, a row is selectable only when its column-0 label
	// normalises to one of them, so a table row never selects a name --json
	// would refuse for the same response. Render sets it from its data; a
	// KeyValue table drawn through RenderTable, SelectsAny or SelectSections
	// directly sets it with WithKeysOf. Nil keeps every label selectable,
	// which is right only when the labels are the response's own keys.
	Keys []string
}

// WithKeysOf returns a copy of d whose Keys are the top-level keys of data,
// judged exactly as --json judges data: a map's keys, the union of a list's
// item keys, or the json tag names of a struct. Keys is never nil, so a value
// with no keys leaves no row selectable.
func (d TableDef) WithKeysOf(data interface{}) TableDef {
	d.Keys = topLevelKeys(data)
	return d
}

// RenderTable renders rows as a styled table with rounded borders.
// The writer handles ANSI stripping for non-TTY and NO_COLOR environments.
//
// When --fields is set, the table is first narrowed to the selected columns.
// A table whose headers include none of the selected names draws nothing; the
// invocation's verdict is then taken by CheckFields. After a change, when no
// name has matched, a table the selection empties is drawn whole instead, so
// the result of the change is never withheld. The selection runs before the
// quiet check, so --quiet never hides a list that matched nothing.
// In quiet mode (and not JSON mode), it then returns nil without producing
// output.
func (f *Formatter) RenderTable(def TableDef, rows [][]string) error {
	if f.sel != nil {
		narrowedDef, narrowedRows, draw := f.sel.filterTable(def, rows)
		if draw {
			def, rows = narrowedDef, narrowedRows
		} else if !f.sel.fullOutputAfterChange() {
			return nil
		}
	}
	if f.quiet && !f.jsonMode {
		return nil
	}

	t := table.New().
		Border(lipgloss.RoundedBorder()).
		BorderStyle(borderStyle).
		Headers(def.Headers...).
		Rows(rows...).
		StyleFunc(func(row, col int) lipgloss.Style {
			if row == table.HeaderRow {
				return headerStyle
			}
			// Status columns use value-based dynamic coloring
			if col == def.StatusColumn && row >= 0 && row < len(rows) {
				return statusStyle(rows[row][col])
			}
			// All other columns use header-name-based semantic coloring
			if col >= 0 && col < len(def.Headers) {
				header := def.Headers[col]
				// "Enabled" and "Risk" columns also get value-based status coloring
				if header == "Enabled" || header == "Risk" {
					if row >= 0 && row < len(rows) {
						return statusStyle(rows[row][col])
					}
				}
				return cellStyleForHeader(header)
			}
			return cellStyle
		})

	_, err := fmt.Fprintln(f.writer, t.String())
	return err
}

// Truncate truncates s to maxLen runes, appending a Unicode ellipsis (U+2026)
// if truncation occurs. Uses rune-based truncation for correct Unicode handling.
func Truncate(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen-1]) + "\u2026"
}
