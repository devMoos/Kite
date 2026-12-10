// Package schedule reads cron expressions and finds the times they name.
//
// An expression has five fields, minute hour day-of-month month day-of-week,
// each "*", a number, a range "a-b", a step "*/n", "a-b/n" or "a/n", or a
// comma list of those. Months and weekdays also take names (jan, mon). As in
// cron, when both day fields are restricted a day matching either one counts.
// The shortcuts @yearly (@annually), @monthly, @weekly, @daily (@midnight) and
// @hourly are accepted, and a leading "CRON_TZ=Europe/Bratislava " (or
// "TZ=...") names the time zone; otherwise the local one is used.
package schedule

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Spec is a parsed expression.
type Spec struct {
	expr                         string
	minute, hour, dom, month, dw uint64 // bit i set: value i matches
	domAny, dowAny               bool
	loc                          *time.Location
}

var shortcuts = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *",
	"@weekly": "0 0 * * 0", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

var monthNames = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
var dayNames = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// Parse reads an expression.
func Parse(expr string) (*Spec, error) {
	s := &Spec{expr: strings.TrimSpace(expr), loc: time.Local}
	rest := s.expr
	if strings.HasPrefix(rest, "CRON_TZ=") || strings.HasPrefix(rest, "TZ=") {
		tz, after, _ := strings.Cut(rest, " ")
		_, name, _ := strings.Cut(tz, "=")
		loc, err := time.LoadLocation(name)
		if err != nil {
			return nil, fmt.Errorf("unknown time zone %q", name)
		}
		s.loc, rest = loc, strings.TrimSpace(after)
	}
	if strings.HasPrefix(rest, "@") {
		full, ok := shortcuts[strings.ToLower(rest)]
		if !ok {
			return nil, fmt.Errorf("unknown shortcut %q (use @hourly, @daily, @weekly, @monthly or @yearly)", rest)
		}
		rest = full
	}
	f := strings.Fields(rest)
	if len(f) != 5 {
		return nil, errors.New("a cron expression has five fields: minute hour day-of-month month day-of-week (e.g. \"0 9 * * 1-5\")")
	}
	var err error
	if s.minute, err = field(f[0], 0, 59, nil, "minute"); err != nil {
		return nil, err
	}
	if s.hour, err = field(f[1], 0, 23, nil, "hour"); err != nil {
		return nil, err
	}
	if s.dom, err = field(f[2], 1, 31, nil, "day of month"); err != nil {
		return nil, err
	}
	if s.month, err = field(f[3], 1, 12, monthNames, "month"); err != nil {
		return nil, err
	}
	if s.dw, err = field(f[4], 0, 7, dayNames, "day of week"); err != nil {
		return nil, err
	}
	if s.dw&(1<<7) != 0 { // 7 is Sunday too
		s.dw |= 1
	}
	// as in cron, a day field that starts with "*" does not restrict the day
	s.domAny, s.dowAny = strings.HasPrefix(f[2], "*"), strings.HasPrefix(f[4], "*")
	return s, nil
}

func field(text string, lo, hi int, names []string, what string) (uint64, error) {
	var bits uint64
	for _, part := range strings.Split(text, ",") {
		bad := fmt.Errorf("%s: %q is not valid (allowed %d-%d)", what, part, lo, hi)
		rng, stepText, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepText)
			if err != nil || n < 1 {
				return 0, bad
			}
			step = n
		}
		a, b := lo, hi
		switch {
		case rng == "*":
		case strings.Contains(rng, "-"):
			x, y, _ := strings.Cut(rng, "-")
			var err1, err2 error
			a, err1 = value(x, names, lo)
			b, err2 = value(y, names, lo)
			if err1 != nil || err2 != nil || a > b {
				return 0, bad
			}
		default:
			v, err := value(rng, names, lo)
			if err != nil {
				return 0, bad
			}
			a = v
			if !hasStep {
				b = v
			}
		}
		if a < lo || b > hi {
			return 0, bad
		}
		for v := a; v <= b; v += step {
			bits |= 1 << uint(v)
		}
	}
	return bits, nil
}

func value(s string, names []string, lo int) (int, error) {
	for i, n := range names {
		if strings.EqualFold(s, n) {
			return i + lo, nil
		}
	}
	return strconv.Atoi(s)
}

// String is the expression as it was written.
func (s *Spec) String() string { return s.expr }

// Location is the time zone the expression is read in.
func (s *Spec) Location() *time.Location { return s.loc }

// Matches reports whether the minute that t falls in is one the expression names.
func (s *Spec) Matches(t time.Time) bool {
	t = t.In(s.loc)
	return s.minute&(1<<uint(t.Minute())) != 0 && s.hour&(1<<uint(t.Hour())) != 0 &&
		s.month&(1<<uint(t.Month())) != 0 && s.dayMatches(t)
}

func (s *Spec) dayMatches(t time.Time) bool {
	d := s.dom&(1<<uint(t.Day())) != 0
	w := s.dw&(1<<uint(t.Weekday())) != 0
	switch {
	case s.domAny && s.dowAny:
		return true
	case s.domAny:
		return w
	case s.dowAny:
		return d
	}
	return d || w
}

// Next is the first matching minute after t, or the zero time when there is
// none in the next five years (as for "0 0 30 2 *").
func (s *Spec) Next(t time.Time) time.Time {
	t = t.In(s.loc).Truncate(time.Minute).Add(time.Minute)
	end := t.AddDate(5, 0, 0)
	for t.Before(end) {
		switch {
		case s.month&(1<<uint(t.Month())) == 0:
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, s.loc)
		case !s.dayMatches(t):
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, s.loc)
		case s.hour&(1<<uint(t.Hour())) == 0:
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, s.loc)
		case s.minute&(1<<uint(t.Minute())) == 0:
			t = t.Add(time.Minute)
		default:
			return t
		}
	}
	return time.Time{}
}
