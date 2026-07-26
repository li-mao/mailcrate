package clock

import (
	"testing"
	"time"
)

func TestSystemNowUsesUTC(t *testing.T) {
	if got := (System{}).Now(); got.Location() != time.UTC {
		t.Fatalf("System.Now() location = %v, want UTC", got.Location())
	}
}

func TestFixedNowConvertsValueToUTC(t *testing.T) {
	value := time.Date(2026, time.July, 26, 12, 0, 0, 0, time.FixedZone("UTC+8", 8*60*60))

	got := (Fixed{Value: value}).Now()
	want := time.Date(2026, time.July, 26, 4, 0, 0, 0, time.UTC)
	if !got.Equal(want) || got.Location() != time.UTC {
		t.Fatalf("Fixed.Now() = %v (%v), want %v (UTC)", got, got.Location(), want)
	}
}
