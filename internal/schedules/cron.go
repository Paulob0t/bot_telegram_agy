package schedules

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// cronSpec is a standard 5-field cron expression (minute hour day-of-month month
// day-of-week), the format Claude Code's CronCreate takes, in local time.
type cronSpec struct {
	min, hour, dom, month, dow [64]bool
	domAny, dowAny             bool
}

func parseCron(expr string) (*cronSpec, error) {
	f := strings.Fields(expr)
	if len(f) != 5 {
		return nil, fmt.Errorf("cron: esperaba 5 campos, hay %d", len(f))
	}
	c := &cronSpec{domAny: f[2] == "*", dowAny: f[4] == "*"}
	fields := []struct {
		set    *[64]bool
		lo, hi int
		raw    string
	}{
		{&c.min, 0, 59, f[0]},
		{&c.hour, 0, 23, f[1]},
		{&c.dom, 1, 31, f[2]},
		{&c.month, 1, 12, f[3]},
		{&c.dow, 0, 7, f[4]},
	}
	for _, fd := range fields {
		if err := parseField(fd.raw, fd.lo, fd.hi, fd.set); err != nil {
			return nil, err
		}
	}
	if c.dow[7] {
		c.dow[0] = true
	}
	return c, nil
}

func parseField(raw string, lo, hi int, set *[64]bool) error {
	for _, part := range strings.Split(raw, ",") {
		step := 1
		if i := strings.IndexByte(part, '/'); i >= 0 {
			n, err := strconv.Atoi(part[i+1:])
			if err != nil || n <= 0 {
				return fmt.Errorf("cron: paso inválido %q", part)
			}
			step, part = n, part[:i]
		}
		from, to := lo, hi
		switch {
		case part == "*":
		case strings.Contains(part, "-"):
			a, b, _ := strings.Cut(part, "-")
			x, err1 := strconv.Atoi(a)
			y, err2 := strconv.Atoi(b)
			if err1 != nil || err2 != nil {
				return fmt.Errorf("cron: rango inválido %q", part)
			}
			from, to = x, y
		default:
			x, err := strconv.Atoi(part)
			if err != nil {
				return fmt.Errorf("cron: valor inválido %q", part)
			}
			from, to = x, x
			if step > 1 {
				to = hi
			}
		}
		if from < lo || to > hi || from > to {
			return fmt.Errorf("cron: %q fuera de rango", part)
		}
		for v := from; v <= to; v += step {
			set[v] = true
		}
	}
	return nil
}

func (c *cronSpec) matchDay(t time.Time) bool {
	dom, dow := c.dom[t.Day()], c.dow[int(t.Weekday())]
	switch {
	case c.domAny && c.dowAny:
		return true
	case c.domAny:
		return dow
	case c.dowAny:
		return dom
	default:
		return dom || dow
	}
}

// next returns the first slot strictly after t, or the zero time when none
// comes within a year.
func (c *cronSpec) next(t time.Time) time.Time {
	t = t.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(1, 0, 0)
	for t.Before(limit) {
		if !c.month[int(t.Month())] || !c.matchDay(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !c.hour[t.Hour()] {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, t.Location())
			continue
		}
		if !c.min[t.Minute()] {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

// prev returns the last slot at or before t, searching back up to 32 days.
func (c *cronSpec) prev(t time.Time) time.Time {
	t = t.Truncate(time.Minute)
	limit := t.AddDate(0, 0, -32)
	for !t.Before(limit) {
		if c.month[int(t.Month())] && c.matchDay(t) && c.hour[t.Hour()] && c.min[t.Minute()] {
			return t
		}
		t = t.Add(-time.Minute)
	}
	return time.Time{}
}
