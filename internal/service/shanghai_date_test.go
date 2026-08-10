package service

import (
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/shanghai"
)

func TestFormalWindowAlwaysCoversExactlySevenShanghaiDates(t *testing.T) {
	plusFourteen := time.FixedZone("UTC+14", 14*60*60)
	for _, test := range []struct {
		name        string
		now         time.Time
		wantCreated time.Time
		wantExpires time.Time
		wantDates   []ShanghaiDate
	}{
		{
			name:        "one second before Shanghai midnight",
			now:         time.Date(2026, time.July, 30, 15, 59, 59, 0, time.UTC),
			wantCreated: time.Date(2026, time.July, 30, 15, 59, 59, 0, time.UTC),
			wantExpires: time.Date(2026, time.August, 5, 16, 0, 0, 0, time.UTC),
			wantDates:   []ShanghaiDate{"2026-07-30", "2026-07-31", "2026-08-01", "2026-08-02", "2026-08-03", "2026-08-04", "2026-08-05"},
		},
		{
			name:        "at Shanghai midnight",
			now:         time.Date(2026, time.July, 30, 16, 0, 0, 0, time.UTC),
			wantCreated: time.Date(2026, time.July, 30, 16, 0, 0, 0, time.UTC),
			wantExpires: time.Date(2026, time.August, 6, 16, 0, 0, 0, time.UTC),
			wantDates:   []ShanghaiDate{"2026-07-31", "2026-08-01", "2026-08-02", "2026-08-03", "2026-08-04", "2026-08-05", "2026-08-06"},
		},
		{
			name:        "month boundary",
			now:         time.Date(2026, time.January, 31, 15, 0, 0, 0, time.UTC),
			wantCreated: time.Date(2026, time.January, 31, 15, 0, 0, 0, time.UTC),
			wantExpires: time.Date(2026, time.February, 6, 16, 0, 0, 0, time.UTC),
			wantDates:   []ShanghaiDate{"2026-01-31", "2026-02-01", "2026-02-02", "2026-02-03", "2026-02-04", "2026-02-05", "2026-02-06"},
		},
		{
			name:        "year boundary",
			now:         time.Date(2026, time.December, 31, 15, 30, 0, 0, time.UTC),
			wantCreated: time.Date(2026, time.December, 31, 15, 30, 0, 0, time.UTC),
			wantExpires: time.Date(2027, time.January, 6, 16, 0, 0, 0, time.UTC),
			wantDates:   []ShanghaiDate{"2026-12-31", "2027-01-01", "2027-01-02", "2027-01-03", "2027-01-04", "2027-01-05", "2027-01-06"},
		},
		{
			name:        "leap day",
			now:         time.Date(2028, time.February, 28, 15, 0, 0, 0, time.UTC),
			wantCreated: time.Date(2028, time.February, 28, 15, 0, 0, 0, time.UTC),
			wantExpires: time.Date(2028, time.March, 5, 16, 0, 0, 0, time.UTC),
			wantDates:   []ShanghaiDate{"2028-02-28", "2028-02-29", "2028-03-01", "2028-03-02", "2028-03-03", "2028-03-04", "2028-03-05"},
		},
		{
			name:        "input location does not change the instant",
			now:         time.Date(2026, time.July, 31, 5, 59, 59, 0, plusFourteen),
			wantCreated: time.Date(2026, time.July, 30, 15, 59, 59, 0, time.UTC),
			wantExpires: time.Date(2026, time.August, 5, 16, 0, 0, 0, time.UTC),
			wantDates:   []ShanghaiDate{"2026-07-30", "2026-07-31", "2026-08-01", "2026-08-02", "2026-08-03", "2026-08-04", "2026-08-05"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			createdAt, expiresAt, dates := formalWindow(test.now)
			if !createdAt.Equal(test.wantCreated) || createdAt.Location() != time.UTC {
				t.Fatalf("createdAt = %v (%v), want UTC %v", createdAt, createdAt.Location(), test.wantCreated)
			}
			if !expiresAt.Equal(test.wantExpires) || expiresAt.Location() != time.UTC {
				t.Fatalf("expiresAt = %v (%v), want UTC %v", expiresAt, expiresAt.Location(), test.wantExpires)
			}
			if len(dates) != len(test.wantDates) {
				t.Fatalf("dates = %#v, want %#v", dates, test.wantDates)
			}
			for index := range dates {
				if dates[index] != test.wantDates[index] {
					t.Fatalf("dates = %#v, want %#v", dates, test.wantDates)
				}
			}
		})
	}
}

func TestShanghaiDateParsingRequiresCanonicalRoundTrip(t *testing.T) {
	parsed, err := parseShanghaiDate("2026-07-30")
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, time.July, 30, 0, 0, 0, 0, shanghai.Location)
	if !parsed.Equal(want) || parsed.Location() != shanghai.Location || shanghaiDate(parsed) != "2026-07-30" {
		t.Fatalf("parsed date = %v (%v), want %v; formatted = %q", parsed, parsed.Location(), want, shanghaiDate(parsed))
	}

	for _, input := range []string{"2026-7-30", "2026-07-3", "2026-02-29", "2026-07-30T00:00:00", " 2026-07-30", "2026-07-30 "} {
		t.Run(input, func(t *testing.T) {
			if parsed, err := parseShanghaiDate(input); err == nil || !parsed.IsZero() {
				t.Fatalf("parseShanghaiDate(%q) = %v, %v; want zero and error", input, parsed, err)
			}
		})
	}
}

func TestShanghaiDateUsesUTCPlusEightWithoutDST(t *testing.T) {
	for _, instant := range []time.Time{
		time.Date(2026, time.January, 15, 0, 0, 0, 0, time.UTC),
		time.Date(2026, time.July, 15, 0, 0, 0, 0, time.UTC),
	} {
		local := instant.In(shanghai.Location)
		_, offset := local.Zone()
		if offset != 8*60*60 {
			t.Fatalf("Shanghai offset at %v = %d, want +08:00", instant, offset)
		}
	}
}
