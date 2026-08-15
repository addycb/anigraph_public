package anime

import (
	"strings"
	"testing"
	"time"
)

func TestCurrentSeasonOrder(t *testing.T) {
	tests := []struct {
		name string
		date time.Time
		want int
	}{
		{name: "winter", date: time.Date(2026, time.January, 15, 0, 0, 0, 0, time.UTC), want: 1},
		{name: "spring", date: time.Date(2026, time.April, 15, 0, 0, 0, 0, time.UTC), want: 2},
		{name: "summer", date: time.Date(2026, time.July, 15, 0, 0, 0, 0, time.UTC), want: 3},
		{name: "fall", date: time.Date(2026, time.October, 15, 0, 0, 0, 0, time.UTC), want: 4},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := currentSeasonOrder(tt.date); got != tt.want {
				t.Fatalf("currentSeasonOrder(%v) = %d, want %d", tt.date, got, tt.want)
			}
		})
	}
}

func TestBuildReleasedOnlyConditionUsesSeasonFallback(t *testing.T) {
	now := time.Date(2026, time.April, 23, 12, 0, 0, 0, time.UTC)
	condition := buildReleasedOnlyCondition(now)

	requiredFragments := []string{
		"a.start_date IS NOT NULL AND a.start_date <= '2026-04-23'",
		"a.start_date IS NULL",
		"a.format IN ('MANGA', 'NOVEL', 'ONE_SHOT')",
		"a.season_year < 2026",
		"a.season_year = 2026",
		"WHEN 'SPRING' THEN 2",
		"END <= 2",
	}

	for _, fragment := range requiredFragments {
		if !strings.Contains(condition, fragment) {
			t.Fatalf("released-only condition missing fragment %q:\n%s", fragment, condition)
		}
	}

	if strings.Contains(condition, "a.start_date IS NULL OR a.start_date <=") {
		t.Fatalf("released-only condition regressed to permissive null-date behavior:\n%s", condition)
	}
}

func TestSubtractStrings(t *testing.T) {
	tests := []struct {
		name   string
		a      []string
		remove []string
		want   []string
	}{
		{name: "no overlap", a: []string{"Action", "Drama"}, remove: []string{"Comedy"}, want: []string{"Action", "Drama"}},
		{name: "drops conflict", a: []string{"Action", "Drama"}, remove: []string{"Drama"}, want: []string{"Action"}},
		{name: "drops all", a: []string{"Action"}, remove: []string{"Action"}, want: []string{}},
		{name: "preserves order", a: []string{"A", "B", "C", "D"}, remove: []string{"B", "D"}, want: []string{"A", "C"}},
		{name: "case sensitive (no false drop)", a: []string{"Action"}, remove: []string{"action"}, want: []string{"Action"}},
		{name: "empty remove returns input", a: []string{"Action"}, remove: nil, want: []string{"Action"}},
		{name: "empty input", a: nil, remove: []string{"Action"}, want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := subtractStrings(tt.a, tt.remove)
			if len(got) != len(tt.want) {
				t.Fatalf("subtractStrings(%v, %v) = %v, want %v", tt.a, tt.remove, got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("subtractStrings(%v, %v) = %v, want %v", tt.a, tt.remove, got, tt.want)
				}
			}
		})
	}
}

func TestSubtractStringsDoesNotMutateInput(t *testing.T) {
	a := []string{"Action", "Drama", "Comedy"}
	_ = subtractStrings(a, []string{"Drama"})
	want := []string{"Action", "Drama", "Comedy"}
	for i := range a {
		if a[i] != want[i] {
			t.Fatalf("input mutated: got %v, want %v", a, want)
		}
	}
}
