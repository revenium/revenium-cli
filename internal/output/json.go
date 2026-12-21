package output

import (
	"encoding/json"
)

// RenderJSON writes data as pretty-printed JSON (2-space indent) to the
// Formatter's writer. It handles both arrays (slices) and single objects
// (structs/maps) since json.Encoder handles both.
//
// When --fields is set, data is narrowed to the selected top-level keys first.
// A value whose keys include none of the selected names writes nothing; the
// invocation's verdict is then taken by CheckFields. After a change, when no
// name has matched, the value is written whole instead, exactly as it would be
// without --fields, so the result of the change is never withheld.
func (f *Formatter) RenderJSON(data interface{}) error {
	if f.sel == nil {
		return f.encode(data)
	}
	out, write := f.sel.filterJSON(data)
	if !write {
		if f.sel.fullOutputAfterChange() {
			return f.encode(data)
		}
		return nil
	}
	return f.encode(out)
}

// RenderJSONUnfiltered writes data verbatim, ignoring --fields. Only CLI-built
// envelopes that are not API data (the dry-run preview) use it.
func (f *Formatter) RenderJSONUnfiltered(data interface{}) error {
	return f.encode(data)
}

// encode writes data as 2-space-indented JSON to the Formatter's writer.
func (f *Formatter) encode(data interface{}) error {
	enc := json.NewEncoder(f.writer)
	enc.SetIndent("", "  ")
	return enc.Encode(data)
}

// RenderJSONError writes a JSON error object to the Formatter's error writer.
// The output shape is {"error": "msg", "exit_code": N, "status": N} with 2-space indent.
// Always writes to errWriter (even in quiet mode -- errors always go to stderr).
func (f *Formatter) RenderJSONError(msg string, statusCode int, exitCode int) error {
	errObj := map[string]interface{}{
		"error":     msg,
		"status":    statusCode,
		"exit_code": exitCode,
	}
	enc := json.NewEncoder(f.errWriter)
	enc.SetIndent("", "  ")
	return enc.Encode(errObj)
}

// Render is a convenience method that dispatches to RenderJSON or RenderTable
// based on the Formatter's mode. Resource commands should call this method.
// If jsonMode is active, data is rendered as JSON; otherwise, the table
// definition and rows are rendered as a styled table.
//
// Render only dispatches. --fields filtering happens inside RenderJSON and
// RenderTable, so every render is filtered exactly once whether it arrives
// here or calls either writer directly.
//
// A KeyValue def that carries no Keys takes them from data first, so its rows
// select only by the top-level keys --json would select for the same response.
func (f *Formatter) Render(def TableDef, rows [][]string, data interface{}) error {
	if f.jsonMode {
		return f.RenderJSON(data)
	}
	if def.KeyValue && def.Keys == nil {
		def = def.WithKeysOf(data)
	}
	return f.RenderTable(def, rows)
}
