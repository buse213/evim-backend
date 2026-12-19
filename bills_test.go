package main

import (
	"testing"
	"time"
)

func TestNextDue(t *testing.T) {
	tests := []struct {
		current string
		dueDay  int
		months  int
		want    string
	}{
		{"2026-12-15", 15, 1, "2027-01-15"},  // Yıl değişimi
		{"2027-01-31", 31, 1, "2027-02-28"},  // Şubat 28 çeker
		{"2027-02-28", 31, 1, "2027-03-31"},  // Martta 31'e döner
		{"2028-01-30", 30, 1, "2028-02-29"},  // Artık yıl
		{"2028-02-29", 29, 12, "2029-02-28"}, // Yıllık ödeme
	}
	for _, test := range tests {
		current, _ := time.Parse("2006-01-02", test.current)
		got := nextDue(current, test.dueDay, test.months).Format("2006-01-02")
		if got != test.want {
			t.Errorf("%s sonrası %s bekleniyordu, %s geldi", test.current, test.want, got)
		}
	}
}