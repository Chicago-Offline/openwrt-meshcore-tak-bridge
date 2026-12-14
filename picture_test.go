package main

import (
	"testing"
	"time"
)

// TestContactAgeClamp pins the behaviour that the unclamped filter got wrong:
// a contact adverting from the future must not read as negative age, because a
// negative duration is never greater than maxAge and the contact would then be
// unfilterable. Case "four days ahead" is the real Chicago mesh observation
// from 2026-12-14.
func TestContactAgeClamp(t *testing.T) {
	now := time.Date(2026, 12, 14, 5, 29, 0, 0, time.UTC)

	cases := []struct {
		name       string
		last       time.Time
		wantAge    time.Duration
		wantSkewed bool
	}{
		{"zero value is ageless", time.Time{}, 0, false},
		{"one hour ago", now.Add(-time.Hour), time.Hour, false},
		{"three days ago", now.Add(-72 * time.Hour), 72 * time.Hour, false},
		{"10s ahead is jitter, not skew", now.Add(10 * time.Second), 0, false},
		{"59s ahead still within tolerance", now.Add(59 * time.Second), 0, false},
		{"five minutes ahead is skew", now.Add(5 * time.Minute), 0, true},
		{"four days ahead is skew", now.Add(96 * time.Hour), 0, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			age, skewed := contactAge(tc.last, now)
			if age != tc.wantAge {
				t.Errorf("age = %v, want %v", age, tc.wantAge)
			}
			if skewed != tc.wantSkewed {
				t.Errorf("skewed = %v, want %v", skewed, tc.wantSkewed)
			}
			if age < 0 {
				t.Errorf("age must never be negative, got %v", age)
			}
		})
	}
}

// TestContactAgeFiltersFutureAdvert is the regression guard: with maxAge set,
// a future-dated contact must be evaluated as fresh (age 0) rather than as a
// negative duration that slips past every threshold.
func TestContactAgeFiltersFutureAdvert(t *testing.T) {
	now := time.Date(2026, 12, 14, 5, 29, 0, 0, time.UTC)
	maxAge := 72 * time.Hour

	future := now.Add(96 * time.Hour)
	age, skewed := contactAge(future, now)
	if !skewed {
		t.Fatal("a contact four days ahead must be reported as skewed")
	}
	if age > maxAge {
		t.Fatalf("clamped age %v must not exceed maxAge %v", age, maxAge)
	}

	// The old expression, kept here to document what was broken.
	if raw := now.Sub(future); raw > maxAge {
		t.Fatal("unreachable: raw future difference is negative")
	} else if raw >= 0 {
		t.Fatalf("expected a negative raw difference, got %v", raw)
	}

	stale := now.Add(-100 * time.Hour)
	if a, _ := contactAge(stale, now); a <= maxAge {
		t.Fatalf("a genuinely stale contact must exceed maxAge, got %v", a)
	}
}
