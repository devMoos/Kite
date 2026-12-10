package schedule

import (
	"strings"
	"testing"
	"time"
)

func TestNext(t *testing.T) {
	utc := func(s string) time.Time {
		v, err := time.Parse("2006-01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct{ expr, from, want string }{
		{"* * * * *", "2026-12-10 09:15", "2026-12-10 09:16"},
		{"*/15 * * * *", "2026-12-10 09:15", "2026-12-10 09:30"},
		{"0 9 * * 1-5", "2026-12-11 09:00", "2026-12-14 09:00"}, // Friday 09:00 -> Monday
		{"0 9 * * mon-fri", "2026-12-12 10:00", "2026-12-14 09:00"},
		{"30 18 1 * *", "2026-12-10 00:00", "2027-01-01 18:30"},
		{"0 0 29 2 *", "2026-03-01 00:00", "2028-02-29 00:00"},
		{"0 12 * jan,jul *", "2026-12-10 00:00", "2027-01-01 12:00"},
		{"@hourly", "2026-12-10 09:59", "2026-12-10 10:00"},
		{"@daily", "2026-12-10 09:00", "2026-12-11 00:00"},
		{"@weekly", "2026-12-10 09:00", "2026-12-13 00:00"},   // Sunday
		{"0 0 * * 7", "2026-12-10 09:00", "2026-12-13 00:00"}, // 7 is Sunday
		{"5/20 * * * *", "2026-12-10 09:30", "2026-12-10 09:45"},
		{"0 0 1,15 * 5", "2026-12-02 00:00", "2026-12-04 00:00"}, // both day fields: either matches
		{"0 0 13 * fri", "2026-12-05 00:00", "2026-12-11 00:00"},
	}
	for _, c := range cases {
		s, err := Parse("CRON_TZ=UTC " + c.expr)
		if err != nil {
			t.Fatalf("%s: %v", c.expr, err)
		}
		if got := s.Next(utc(c.from)).UTC().Format("2006-01-02 15:04"); got != c.want {
			t.Errorf("%s after %s: got %s, want %s", c.expr, c.from, got, c.want)
		}
		if !s.Matches(utc(c.want)) {
			t.Errorf("%s does not match its own next time %s", c.expr, c.want)
		}
	}
	never, _ := Parse("0 0 30 2 *")
	if n := never.Next(time.Now()); !n.IsZero() {
		t.Errorf("February 30th came: %v", n)
	}
}

func TestTimeZone(t *testing.T) {
	s, err := Parse("CRON_TZ=Asia/Kolkata 0 9 * * *") // UTC+05:30
	if err != nil {
		t.Skip("no time zone data:", err)
	}
	from := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	if got := s.Next(from).UTC(); !got.Equal(time.Date(2026, 12, 10, 3, 30, 0, 0, time.UTC)) {
		t.Fatalf("09:00 in Kolkata: %v", got)
	}
	s, _ = Parse("CRON_TZ=Asia/Kolkata 0 * * * *")
	if got := s.Next(time.Date(2026, 12, 10, 3, 31, 0, 0, time.UTC)).UTC(); !got.Equal(time.Date(2026, 12, 10, 4, 30, 0, 0, time.UTC)) {
		t.Fatalf("on the hour in Kolkata: %v", got)
	}
}

func TestParseErrors(t *testing.T) {
	for expr, want := range map[string]string{
		"* * * *":                  "five fields",
		"60 * * * *":               "minute",
		"* 24 * * *":               "hour",
		"* * 0 * *":                "day of month",
		"* * * 13 *":               "month",
		"* * * * 8":                "day of week",
		"*/0 * * * *":              "minute",
		"5-1 * * * *":              "minute",
		"@sometimes":               "unknown shortcut",
		"CRON_TZ=Nowhere/X @daily": "time zone",
		"* * * foo *":              "month",
	} {
		if _, err := Parse(expr); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want an error about %s", expr, err, want)
		}
	}
}
