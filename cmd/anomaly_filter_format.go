package cmd

import "strings"

// FormatAnomalyFilters renders an anomaly rule's filters as
// "DIMENSION OPERATOR VALUE" entries joined by "; ", with an IN filter's values
// joined by ",". It keeps the server's array order and each IN list's order,
// and emits every value verbatim: no trimming, case folding or normalization. A
// value containing "; " or "," is therefore ambiguous in the table; --json
// stays exact.
//
// nil, a non-array, an empty array, or an array with no map element renders as
// "", so each caller picks its own empty form (the anomaly table's em dash, or
// no guardrail note at all). Non-map elements are skipped.
//
// The anomaly table and the guardrail extra-scope note both use this, so the
// two always describe a filter the same way. The result is server text: a
// caller printing it outside a table cell must quote it.
func FormatAnomalyFilters(v interface{}) string {
	items, ok := v.([]interface{})
	if !ok || len(items) == 0 {
		return ""
	}
	entries := make([]string, 0, len(items))
	for _, item := range items {
		f, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		dim, _ := f["dimension"].(string)
		op, _ := f["operator"].(string)
		val, _ := f["value"].(string)
		if values, ok := f["values"].([]interface{}); ok && len(values) > 0 {
			parts := make([]string, 0, len(values))
			for _, e := range values {
				if s, ok := e.(string); ok {
					parts = append(parts, s)
				}
			}
			val = strings.Join(parts, ",")
		}
		entries = append(entries, dim+" "+op+" "+val)
	}
	return strings.Join(entries, "; ")
}
