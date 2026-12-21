// SPDX-License-Identifier: AGPL-3.0-only

package uptime

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// cronSpec is a standard 5-field cron expression (minute hour day-of-month month day-of-week)
// with *, lists, ranges, steps, month and weekday names and the @hourly/@daily/@weekly/@monthly/
// @yearly macros. Like Vixie cron, a restricted day-of-month and day-of-week match on either.
// ponytail: own ~80 lines instead of a cron library; no seconds field, no L/W/# extensions.
type cronSpec struct {
	min, hour, dom, month, dow uint64 // bit sets
	domStar, dowStar           bool
}

var cronMacros = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *", "@weekly": "0 0 * * 0",
	"@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

var cronNames = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

func parseCron(s string) (cronSpec, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if m, ok := cronMacros[s]; ok {
		s = m
	}
	f := strings.Fields(s)
	if len(f) != 5 {
		return cronSpec{}, errors.New("needs 5 fields: minute hour day month weekday")
	}
	var c cronSpec
	var err error
	bounds := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	sets := [5]*uint64{&c.min, &c.hour, &c.dom, &c.month, &c.dow}
	for i, field := range f {
		if *sets[i], err = cronField(field, bounds[i][0], bounds[i][1]); err != nil {
			return cronSpec{}, err
		}
	}
	if c.dow&(1<<7) != 0 { // 7 is Sunday too
		c.dow |= 1
	}
	c.domStar, c.dowStar = f[2] == "*" || f[2] == "?", f[4] == "*" || f[4] == "?"
	return c, nil
}

func cronField(field string, lo, hi int) (uint64, error) {
	var set uint64
	num := func(s string) (int, error) {
		if n, ok := cronNames[s]; ok {
			return n, nil
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < lo || n > hi {
			return 0, errors.New("value " + strconv.Quote(s) + " out of range " + strconv.Itoa(lo) + "-" + strconv.Itoa(hi))
		}
		return n, nil
	}
	for part := range strings.SplitSeq(field, ",") {
		rng, stepS, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepS)
			if err != nil || n < 1 {
				return 0, errors.New("invalid step " + strconv.Quote(stepS))
			}
			step = n
		}
		a, b := lo, hi
		if rng != "*" && rng != "?" {
			x, y, isRange := strings.Cut(rng, "-")
			var err error
			if a, err = num(x); err != nil {
				return 0, err
			}
			b = a
			if isRange {
				if b, err = num(y); err != nil {
					return 0, err
				}
			} else if hasStep {
				b = hi // "5/15" = from 5 every 15
			}
			if b < a {
				return 0, errors.New("range " + strconv.Quote(rng) + " is backwards")
			}
		}
		for i := a; i <= b; i += step {
			set |= 1 << i
		}
	}
	return set, nil
}

func (c cronSpec) dayMatches(t time.Time) bool {
	dom, dow := c.dom&(1<<t.Day()) != 0, c.dow&(1<<int(t.Weekday())) != 0
	if c.domStar || c.dowStar {
		return dom && dow
	}
	return dom || dow
}

const everyHour = 1<<24 - 1

// next returns the first matching minute strictly after t, in t's location; zero if none within 5
// years. It only ever adds to t: time.Date may answer an earlier instant for a local time a DST
// change skips, which would never get past that day. A local time that occurs twice when the clock
// goes back matches once (the first), like cron runs a daily job, unless the spec runs every hour.
func (c cronSpec) next(t time.Time) time.Time {
	t = t.Truncate(time.Minute).Add(time.Minute)
	end := t.AddDate(5, 0, 0)
	for t.Before(end) {
		switch {
		case c.month&(1<<int(t.Month())) == 0 || !c.dayMatches(t) || c.hour&(1<<t.Hour()) == 0:
			t = t.Add(time.Duration(60-t.Minute()) * time.Minute) // the next full hour; not Truncate: offsets like +05:30
		case c.min&(1<<t.Minute()) == 0 || c.hour != everyHour && repeated(t):
			t = t.Add(time.Minute)
		default:
			return t
		}
	}
	return time.Time{}
}

// repeated reports whether t's local time already occurred once, before the clock went back.
func repeated(t time.Time) bool {
	_, now := t.Zone()
	_, before := t.Add(-3 * time.Hour).Zone()
	if before <= now {
		return false
	}
	_, first := t.Add(time.Duration(now-before) * time.Second).Zone()
	return first == before
}
