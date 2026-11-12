package cp

import (
	"testing"
	"time"
)

func TestCronNext(t *testing.T) {
	utc := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse("2006-01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct{ expr, after, want string }{
		{"*/2 * * * *", "2026-11-12 10:00", "2026-11-12 10:02"},
		{"*/2 * * * *", "2026-11-12 10:01", "2026-11-12 10:02"},
		{"*/15 * * * *", "2026-11-12 10:59", "2026-11-12 11:00"},
		{"0 3 * * *", "2026-11-12 03:00", "2026-11-13 03:00"},        // strictly after
		{"30 9 * * MON-FRI", "2026-11-13 10:00", "2026-11-16 09:30"}, // Friday after 9:30 -> Monday
		{"0 0 1 * *", "2026-12-15 00:00", "2027-01-01 00:00"},
		{"0 0 29 2 *", "2026-03-01 00:00", "2028-02-29 00:00"},  // the next leap day
		{"0 9 1 * MON", "2026-11-12 00:00", "2026-11-16 09:00"}, // both days restricted: either matches
		{"0 9 1 * MON", "2026-11-24 00:00", "2026-11-30 09:00"},
		{"0 0 * * 7", "2026-11-12 00:00", "2026-11-15 00:00"}, // 7 is Sunday
		{"5/20 * * * *", "2026-11-12 10:06", "2026-11-12 10:25"},
		{"@hourly", "2026-11-12 10:00", "2026-11-12 11:00"},
		{"0 12 * JUN *", "2026-11-12 00:00", "2027-06-01 12:00"},
	}
	for _, c := range cases {
		spec, err := parseCron(c.expr)
		if err != nil {
			t.Fatalf("%s: %v", c.expr, err)
		}
		if got := spec.next(utc(c.after)); !got.Equal(utc(c.want)) {
			t.Errorf("%s after %s: got %s, want %s", c.expr, c.after, got.Format("2006-01-02 15:04 Mon"), c.want)
		}
	}
}

func TestCronRejects(t *testing.T) {
	for _, expr := range []string{"", "* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8",
		"*/0 * * * *", "5-1 * * * *", "a * * * *", "* * * * * *"} {
		if _, err := parseCron(expr); err == nil {
			t.Errorf("%q: accepted", expr)
		}
	}
	if _, err := nextRun("0 0 30 2 *", "UTC", time.Now()); err == nil {
		t.Error("February 30th: accepted")
	}
}

func TestCronTimeZones(t *testing.T) {
	// 03:00 in Karachi (UTC+5) is 22:00 UTC the day before.
	got, err := nextRun("0 3 * * *", "Asia/Karachi", time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 11, 12, 22, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("got %s, want %s", got.UTC(), want)
	}
	// New York springs forward on 2027-03-14: 02:30 does not exist that night,
	// so that day has no run, and the next is 02:30 on the 15th.
	ny, _ := time.LoadLocation("America/New_York")
	got, err = nextRun("30 2 * * *", "America/New_York", time.Date(2027, 3, 13, 12, 0, 0, 0, ny))
	if err != nil {
		t.Fatal(err)
	}
	if got.Day() != 15 || got.Hour() != 2 || got.Minute() != 30 {
		t.Errorf("spring forward: got %s", got)
	}
	// Each run comes after the last one, through the night the clocks go back.
	after := time.Date(2027, 11, 6, 23, 0, 0, 0, ny)
	for i := 0; i < 6; i++ {
		n, err := nextRun("*/30 * * * *", "America/New_York", after)
		if err != nil || !n.After(after) {
			t.Fatalf("fall back: %s after %s (%v)", n, after, err)
		}
		after = n
	}
	for _, tz := range []string{"Mars/Base", "Local"} {
		if _, err := loadZone(tz); err == nil {
			t.Errorf("%s: accepted", tz)
		}
	}
}
