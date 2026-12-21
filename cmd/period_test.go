package cmd

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const day = 24 * time.Hour

// TestCoveringPeriod pins every boundary of the covering-period lookup: a span
// maps to the smallest period whose reach is at least that span, an exact
// match stays on the shorter period, one nanosecond past it moves up, and a
// span wider than the widest period is refused rather than silently clamped.
func TestCoveringPeriod(t *testing.T) {
	cases := []struct {
		name   string
		span   time.Duration
		want   string
		wantOK bool
	}{
		{"zero", 0, "HOUR", true},
		{"negative", -time.Minute, "HOUR", true},
		{"exactly one hour", time.Hour, "HOUR", true},
		{"one hour and a nanosecond", time.Hour + time.Nanosecond, "EIGHT_HOURS", true},
		{"exactly eight hours", 8 * time.Hour, "EIGHT_HOURS", true},
		{"exactly 24 hours", day, "TWENTY_FOUR_HOURS", true},
		{"24 hours and ten minutes", day + 10*time.Minute, "SEVEN_DAYS", true},
		{"exactly 30 days", 30 * day, "THIRTY_DAYS", true},
		{"62 days", 62 * day, "NINETY_DAYS", true},
		{"exactly 180 days", 180 * day, "SIX_MONTHS", true},
		{"exactly 365 days", 365 * day, "TWELVE_MONTHS", true},
		{"365 days and a nanosecond", 365*day + time.Nanosecond, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := CoveringPeriod(tc.span)
			assert.Equal(t, tc.wantOK, ok, "ok for span %v", tc.span)
			assert.Equal(t, tc.want, got, "period for span %v", tc.span)
		})
	}
}

// TestPeriodSpans keeps the span table and the period enum in lockstep: a
// value added to either list without the other, a zero span, or spans out of
// order fail here and name the offending value.
func TestPeriodSpans(t *testing.T) {
	require.Len(t, periodSpans, len(validPeriods),
		"periodSpans and validPeriods must list the same values; a period without a span (or a span without a period) cannot be chosen correctly")

	var prev time.Duration
	for i, p := range validPeriods {
		span, ok := periodSpans[p]
		require.True(t, ok, "period %q has no span in periodSpans", p)
		assert.Greater(t, span, time.Duration(0), "period %q must have a positive span", p)
		if i > 0 {
			assert.Greater(t, span, prev,
				"period %q (%v) must reach further than %q (%v): spans must strictly increase in enum order",
				p, span, validPeriods[i-1], prev)
		}
		prev = span
	}
}

// TestWidestPeriod pins the fallback used when no start time bounds a search:
// the last value of the enum and its span.
func TestWidestPeriod(t *testing.T) {
	p, span := WidestPeriod()
	assert.Equal(t, "TWELVE_MONTHS", p)
	assert.Equal(t, 365*day, span)
	assert.Equal(t, validPeriods[len(validPeriods)-1], p, "the widest period must be the last enum value")
}
