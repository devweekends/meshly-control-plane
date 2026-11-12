package cp

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // time zones even on a server image without /usr/share/zoneinfo
)

// Cron expressions: the five classic fields, read in a job's time zone.
//
//	minute  hour  day-of-month  month  day-of-week
//	0-59    0-23  1-31          1-12   0-6 (0 and 7 are Sunday)
//
// Each field is *, a number, a range (1-5), a list (1,15,30), or any of these
// with a step (*/15, 8-18/2). Months and days also take names (JAN, MON).
// @hourly, @daily, @weekly, @monthly and @yearly are shorthands.
//
// As in Vixie cron, when both day fields are restricted a day matches if
// either does ("0 9 1 * MON": the 1st of the month and every Monday); when one
// is *, only the other counts.
//
// Written here rather than taken from a library: it is small, and every line
// of it is ours to explain.

type cronSpec struct {
	minute, hour, dom, month, dow uint64 // bit n set: value n matches
	domAny, dowAny                bool   // the field was * (or */n)
}

var cronMacros = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *",
	"@weekly": "0 0 * * 0", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

var monthNames = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}

var dayNames = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}

func parseCron(expr string) (cronSpec, error) {
	expr = strings.TrimSpace(expr)
	if m, ok := cronMacros[strings.ToLower(expr)]; ok {
		expr = m
	}
	f := strings.Fields(expr)
	if len(f) != 5 {
		return cronSpec{}, errors.New("a schedule has five fields: minute hour day-of-month month day-of-week, e.g. */15 * * * *")
	}
	var c cronSpec
	var err error
	fields := []struct {
		name     string
		lo, hi   int
		names    map[string]int
		bits     *uint64
		starFlag *bool
	}{
		{"minute", 0, 59, nil, &c.minute, nil},
		{"hour", 0, 23, nil, &c.hour, nil},
		{"day of month", 1, 31, nil, &c.dom, &c.domAny},
		{"month", 1, 12, monthNames, &c.month, nil},
		{"day of week", 0, 7, dayNames, &c.dow, &c.dowAny},
	}
	for i, fd := range fields {
		if *fd.bits, err = parseCronField(f[i], fd.lo, fd.hi, fd.names); err != nil {
			return cronSpec{}, fmt.Errorf("%s %q: %w", fd.name, f[i], err)
		}
		if fd.starFlag != nil {
			*fd.starFlag = strings.HasPrefix(f[i], "*")
		}
	}
	if c.dow&(1<<7) != 0 { // 7 is Sunday too
		c.dow = c.dow&^(1<<7) | 1
	}
	return c, nil
}

// parseCronField turns one field into a bit set of the values it matches.
func parseCronField(s string, lo, hi int, names map[string]int) (uint64, error) {
	var bits uint64
	for _, part := range strings.Split(s, ",") {
		rng, step := part, 1
		if i := strings.IndexByte(part, '/'); i >= 0 {
			n, err := strconv.Atoi(part[i+1:])
			if err != nil || n <= 0 {
				return 0, errors.New("a step is a positive number, as in */5")
			}
			rng, step = part[:i], n
		}
		var from, to int
		switch {
		case rng == "*":
			from, to = lo, hi
		case strings.Contains(rng, "-"):
			a, b, _ := strings.Cut(rng, "-")
			var err error
			if from, err = cronValue(a, names); err != nil {
				return 0, err
			}
			if to, err = cronValue(b, names); err != nil {
				return 0, err
			}
		default:
			v, err := cronValue(rng, names)
			if err != nil {
				return 0, err
			}
			from, to = v, v
			if step > 1 { // "5/15" means from 5 to the end, every 15
				to = hi
			}
		}
		if from < lo || to > hi || from > to {
			return 0, fmt.Errorf("values are %d to %d", lo, hi)
		}
		for v := from; v <= to; v += step {
			bits |= 1 << uint(v)
		}
	}
	return bits, nil
}

func cronValue(s string, names map[string]int) (int, error) {
	if v, ok := names[strings.ToLower(s)]; ok {
		return v, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, errors.New("not a number: " + s)
	}
	return v, nil
}

func (c cronSpec) dayMatches(t time.Time) bool {
	dom := c.dom&(1<<uint(t.Day())) != 0
	dow := c.dow&(1<<uint(t.Weekday())) != 0
	if c.domAny || c.dowAny {
		return dom && dow
	}
	return dom || dow
}

// next is the first minute strictly after `after` that the schedule matches,
// in after's time zone, or the zero time if none comes within five years (a
// schedule such as "0 0 30 2 *", February 30th).
//
// It moves forward a month, a day or an hour at a time while the larger field
// does not match, so it takes a few dozen steps, not a step per minute. A time
// that does not exist on a spring-forward night (02:30 in New York) has no run
// that day; on the night the clocks go back, a repeated hour runs once.
func (c cronSpec) next(after time.Time) time.Time {
	loc := after.Location()
	t := after.Truncate(time.Minute).Add(time.Minute)
	end := t.AddDate(5, 0, 0)
	for t.Before(end) {
		prev := t
		y, mo, d := t.Date()
		switch {
		case c.month&(1<<uint(mo)) == 0:
			t = time.Date(y, mo+1, 1, 0, 0, 0, 0, loc)
		case !c.dayMatches(t):
			t = time.Date(y, mo, d+1, 0, 0, 0, 0, loc)
		case c.hour&(1<<uint(t.Hour())) == 0:
			t = time.Date(y, mo, d, t.Hour()+1, 0, 0, 0, loc)
		case c.minute&(1<<uint(t.Minute())) == 0:
			t = t.Add(time.Minute)
		default:
			return t
		}
		if !t.After(prev) { // never go back, whatever a clock change does
			t = prev.Add(time.Minute)
		}
	}
	return time.Time{}
}

// nextRun is when a schedule next fires after `after`, in the time zone tz.
func nextRun(expr, tz string, after time.Time) (time.Time, error) {
	c, err := parseCron(expr)
	if err != nil {
		return time.Time{}, err
	}
	loc, err := loadZone(tz)
	if err != nil {
		return time.Time{}, err
	}
	t := c.next(after.In(loc))
	if t.IsZero() {
		return t, errors.New("this schedule never runs (no such date in the next five years)")
	}
	return t, nil
}

// loadZone reads an IANA time zone name, such as Asia/Karachi; "" is UTC.
func loadZone(tz string) (*time.Location, error) {
	if tz == "" {
		return time.UTC, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil || tz == "Local" { // Local is the server's zone, which nobody chose
		return nil, fmt.Errorf("unknown time zone %q: use a name such as UTC or Asia/Karachi", tz)
	}
	return loc, nil
}
