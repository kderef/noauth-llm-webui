package tools

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the Docker image has no time zone files
)

const (
	maxDateInput = 100    // bytes per argument
	maxShift     = 100000 // of any unit; keeps results and loops small
)

var errDateRange = errors.New("only the years 1 to 9999 are supported")

type dateArgs struct {
	Date   string `json:"date"`
	Until  string `json:"until"`
	Add    string `json:"add"`
	Zone   string `json:"zone"`
	ToZone string `json:"to_zone"`
}

// moment is a day, or a day with a time. Plain days are kept in UTC, where every
// day has 24 hours.
type moment struct {
	time.Time
	timed bool
}

func dayOf(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func (m moment) String() string {
	year, week := m.ISOWeek()
	s := m.Format("Monday, 2 January 2006")
	if m.timed {
		s += m.Format(", 15:04 (UTC-07:00)")
	}
	return fmt.Sprintf("%s, week %d of %d", s, week, year)
}

// workOutDate describes a date, moves it, compares it with another, or converts it
// to another time zone. Errors never quote the arguments, which a web page may
// have steered.
func workOutDate(args dateArgs, now time.Time) (string, error) {
	for _, s := range []*string{&args.Date, &args.Until, &args.Add, &args.Zone, &args.ToZone} {
		if *s = strings.TrimSpace(*s); len(*s) > maxDateInput {
			return "", errors.New("the arguments are too long")
		}
	}
	if args.Add != "" && args.Until != "" {
		return "", errors.New("use either add or until, not both")
	}
	zone, err := findZone(args.Zone, now.Location())
	if err != nil {
		return "", err
	}
	now = now.In(zone)
	from, err := parseMoment(args.Date, now)
	if err != nil {
		return "", err
	}
	lines := []string{from.String()}

	if args.Add != "" {
		if from, err = shift(from, args.Add); err != nil {
			return "", err
		}
		lines = append(lines, args.Add+": "+from.String())
	}
	if args.Until != "" {
		until, err := parseMoment(args.Until, now)
		if err != nil {
			return "", err
		}
		lines = append(lines, until.String(), difference(from, until))
	}
	if args.ToZone != "" {
		if !from.timed {
			return "", errors.New("converting to another time zone needs a time, as in 2027-03-14 15:00")
		}
		to, err := findZone(args.ToZone, nil)
		if err != nil {
			return "", err
		}
		there := moment{from.In(to), true}
		lines = append(lines, args.ToZone+": "+there.String(), "The clock there is "+clockGap(from.Time, there.Time))
	}
	if args.Date != "" || args.Add != "" {
		lines = append(lines, "Today is "+now.Format("Monday, 2 January 2006"))
	}
	return strings.Join(lines, "\n"), nil
}

// clockGap is spelled out because the model got it wrong from the two times.
func clockGap(here, there time.Time) string {
	_, a := here.Zone()
	_, b := there.Zone()
	minutes, direction := (b-a)/60, "ahead"
	if minutes == 0 {
		return "the same"
	}
	if minutes < 0 {
		minutes, direction = -minutes, "behind"
	}
	return joinCounts(minutes/60, "hour", minutes%60, "minute") + " " + direction
}

func findZone(name string, fallback *time.Location) (*time.Location, error) {
	if name == "" {
		return fallback, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, errors.New("unknown time zone; use names like Europe/Amsterdam, America/New_York or UTC")
	}
	return loc, nil
}

var isoWeek = regexp.MustCompile(`^(\d{4})-?W(\d{1,2})$`)

func parseMoment(s string, now time.Time) (moment, error) {
	today := dayOf(now)
	switch strings.ToLower(s) {
	case "", "now":
		return moment{now, true}, nil
	case "today":
		return moment{today, false}, nil
	case "tomorrow":
		return moment{today.AddDate(0, 0, 1), false}, nil
	case "yesterday":
		return moment{today.AddDate(0, 0, -1), false}, nil
	}
	for i := 1; i <= 7; i++ {
		if d := today.AddDate(0, 0, i); strings.EqualFold(s, d.Weekday().String()) {
			return moment{d, false}, nil
		}
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return inRange(moment{t, false})
	}
	// Without a year: the next one, today included. 29 February can be 8 years off.
	for y := today.Year(); y <= today.Year()+8; y++ {
		if t, err := time.Parse(time.DateOnly, fmt.Sprintf("%04d-%s", y, s)); err == nil && !t.Before(today) {
			return moment{t, false}, nil
		}
	}
	if m := isoWeek.FindStringSubmatch(strings.ToUpper(s)); m != nil {
		year, _ := strconv.Atoi(m[1])
		week, _ := strconv.Atoi(m[2])
		first := time.Date(year, 1, 4, 0, 0, 0, 0, time.UTC) // always in week 1
		monday := first.AddDate(0, 0, -(int(first.Weekday())+6)%7+7*(week-1))
		if y, w := monday.ISOWeek(); y != year || w != week {
			return moment{}, errors.New("that year has no such week")
		}
		return inRange(moment{monday, false})
	}
	clock := strings.TrimPrefix(strings.ToLower(s), "today ")
	if len(clock) > 10 {
		clock = strings.Replace(clock, "t", " ", 1)
	} else {
		clock = today.Format(time.DateOnly) + " " + clock
	}
	for _, layout := range []string{"2006-01-02 15:04", time.DateTime} {
		if wall, err := time.Parse(layout, clock); err == nil {
			t, err := time.ParseInLocation(layout, clock, now.Location())
			if err != nil || t.Hour() != wall.Hour() || t.Minute() != wall.Minute() {
				return moment{}, errors.New("that time does not exist: the clocks go forward then")
			}
			return inRange(moment{t, true})
		}
	}
	return moment{}, errors.New("unreadable or impossible date; write 2027-03-14, 03-14 for the next one, " +
		"2027-03-14 15:00, 15:00, 2027-W12, a weekday in English, today or now")
}

func inRange(m moment) (moment, error) {
	if y := m.Year(); y < 1 || y > 9999 {
		return m, errDateRange
	}
	return m, nil
}

var shiftPart = regexp.MustCompile(`^([+-]?)\s*(\d{1,6})\s*(year|month|week|working day|workday|day|hour|minute)s?\b[\s,]*(?:and\s+)?`)

// shift moves a date by amounts like "-2 weeks 3 days"; a sign also counts for the
// amounts after it.
func shift(m moment, amounts string) (moment, error) {
	sign := 1
	for rest := strings.ToLower(amounts); rest != ""; {
		part := shiftPart.FindStringSubmatch(rest)
		if part == nil {
			return m, errors.New("unreadable amount; write for example 3 months, -10 days, 2 weeks 3 days, 5 workdays or 90 minutes")
		}
		rest = rest[len(part[0]):]
		switch part[1] {
		case "-":
			sign = -1
		case "+":
			sign = 1
		}
		n, _ := strconv.Atoi(part[2])
		if n > maxShift {
			return m, fmt.Errorf("at most %d at once", maxShift)
		}
		n *= sign
		switch unit := part[3]; unit {
		case "year":
			m.Time = addMonths(m.Time, 12*n)
		case "month":
			m.Time = addMonths(m.Time, n)
		case "week":
			m.Time = m.AddDate(0, 0, 7*n)
		case "day":
			m.Time = m.AddDate(0, 0, n)
		case "workday", "working day":
			for ; n != 0; n -= sign {
				m.Time = m.AddDate(0, 0, sign)
				for !isWorkday(m.Time) {
					m.Time = m.AddDate(0, 0, sign)
				}
			}
		default:
			if !m.timed {
				return m, errors.New("adding hours or minutes needs a time, as in 2027-03-14 15:00")
			}
			step := time.Minute
			if unit == "hour" {
				step = time.Hour
			}
			m.Time = m.Add(time.Duration(n) * step)
		}
		if _, err := inRange(m); err != nil {
			return m, err
		}
	}
	return m, nil
}

// addMonths stays within the month: 31 January plus one month is 28 February,
// where AddDate would give 3 March.
func addMonths(t time.Time, n int) time.Time {
	first := time.Date(t.Year(), t.Month()+time.Month(n), 1, 0, 0, 0, 0, time.UTC)
	last := first.AddDate(0, 1, -1).Day()
	return time.Date(first.Year(), first.Month(), min(t.Day(), last), t.Hour(), t.Minute(), t.Second(), 0, t.Location())
}

func isWorkday(t time.Time) bool {
	return t.Weekday() != time.Saturday && t.Weekday() != time.Sunday
}

func difference(from, until moment) string {
	a, b := dayOf(from.Time), dayOf(until.Time)
	direction := "later"
	if b.Before(a) {
		a, b, direction = b, a, "earlier"
	}
	// Not Sub: a Duration ends at 292 years.
	days := int((b.Unix() - a.Unix()) / 86400)
	var out string
	if days == 0 {
		out = "The same day"
	} else {
		out = fmt.Sprintf("The second date is %s %s", count(days, "day"), direction)
		if days >= 7 {
			out += " = " + joinCounts(days/7, "week", days%7, "day")
		}
		months := (b.Year()-a.Year())*12 + int(b.Month()-a.Month())
		if addMonths(a, months).After(b) {
			months--
		}
		if months > 0 {
			rest := int((b.Unix() - addMonths(a, months).Unix()) / 86400)
			out += " = " + joinCounts(months/12, "year", months%12, "month", rest, "day")
		}
		workdays := days / 7 * 5
		for d := a.AddDate(0, 0, days/7*7); !d.After(b); d = d.AddDate(0, 0, 1) {
			if isWorkday(d) {
				workdays++
			}
		}
		out += fmt.Sprintf("\nCounting both the first and the last day: %s, of which %d Monday to Friday (public holidays not taken off)",
			count(days+1, "day"), workdays)
	}
	if from.timed && until.timed {
		minutes := int(until.Unix()/60 - from.Unix()/60)
		direction = "later"
		if minutes < 0 {
			minutes, direction = -minutes, "earlier"
		}
		out += fmt.Sprintf("\nWith the times: %s %s", joinCounts(minutes/60, "hour", minutes%60, "minute"), direction)
	}
	return out
}

func count(n int, unit string) string {
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}

// joinCounts takes pairs of number and unit, and leaves out the zeros.
func joinCounts(pairs ...any) string {
	var parts []string
	for i := 0; i < len(pairs); i += 2 {
		if n := pairs[i].(int); n != 0 {
			parts = append(parts, count(n, pairs[i+1].(string)))
		}
	}
	if len(parts) == 0 {
		return "0 minutes"
	}
	return strings.Join(parts, " ")
}
