package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestFormatAnomalyFilters pins the shared filter renderer: "" for anything
// that declares no filter, DIM OP value for one filter, an IN filter's values
// joined by ",", and mixed filters joined by "; " in server order.
func TestFormatAnomalyFilters(t *testing.T) {
	tests := []struct {
		name string
		in   interface{}
		want string
	}{
		{"nil", nil, ""},
		{"non-array", "TASK_TYPE IS a", ""},
		{"non-array map", map[string]interface{}{"dimension": "TASK_TYPE"}, ""},
		{"empty array", []interface{}{}, ""},
		{"array of non-maps", []interface{}{"a", 1.0, nil}, ""},
		{"one IS filter", []interface{}{filterMap("TASK_TYPE", "IS", "a")}, "TASK_TYPE IS a"},
		{"one IN filter", []interface{}{inFilterMap("TASK_TYPE", "a", "b")}, "TASK_TYPE IN a,b"},
		{
			"mixed filters keep server order",
			[]interface{}{
				filterMap("MODEL", "IS", "gpt-4o"),
				inFilterMap("TASK_TYPE", "a", "b"),
				filterMap("PROVIDER", "IS_NOT", "openai"),
			},
			"MODEL IS gpt-4o; TASK_TYPE IN a,b; PROVIDER IS_NOT openai",
		},
		{
			"non-map elements are skipped",
			[]interface{}{"junk", filterMap("TASK_TYPE", "IS", "a")},
			"TASK_TYPE IS a",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, FormatAnomalyFilters(tc.in))
		})
	}
}
