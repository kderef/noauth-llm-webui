package main

import (
	"strings"
	"testing"
	"time"
)

func testNow(t *testing.T) time.Time {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	return time.Date(2026, 12, 31, 16, 20, 30, 0, loc) // a Thursday
}

func TestWorkOutDate(t *testing.T) {
	now := testNow(t)
	for _, c := range []struct {
		args dateArgs
		want string // each part between | must be in the result
	}{
		{dateArgs{}, "Thursday, 31 December 2026, 16:20 (UTC+01:00), week 53 of 2026"},
		{dateArgs{Date: "2027-01-01"}, "Friday, 1 January 2027, week 53 of 2026|Today is Thursday, 31 December 2026"},
		{dateArgs{Date: "2027-W12"}, "Monday, 22 March 2027, week 12 of 2027"},
		{dateArgs{Date: "thursday"}, "7 January 2027"},
		{dateArgs{Date: "02-29"}, "Tuesday, 29 February 2028"},
		{dateArgs{Date: "today", Until: "12-31"}, "The same day"},
		{dateArgs{Until: "12-25"}, "25 December 2027|359 days later = 51 weeks 2 days = 11 months 25 days"},
		{dateArgs{Date: "1990-05-12", Until: "today"}, "= 36 years 7 months 19 days"},
		{dateArgs{Date: "2024-02-29", Until: "2025-02-28"}, "365 days later = 52 weeks 1 day = 1 year\n"},
		{dateArgs{Date: "2027-01-31", Until: "2027-03-01"}, "= 1 month 1 day"},
		{dateArgs{Date: "2027-01-04", Until: "2027-01-08"}, "4 days later|last day: 5 days, of which 5 Monday"},
		{dateArgs{Date: "2027-01-02", Until: "2027-01-18"}, "last day: 17 days, of which 11 Monday"},
		{dateArgs{Date: "2027-01-08", Until: "2027-01-07"}, "1 day earlier"},
		{dateArgs{Date: "0001-01-01", Until: "9999-12-31"}, "3652058 days later"},
		// The clocks go forward on 28 March 2027.
		{dateArgs{Date: "2027-03-27 12:00", Until: "2027-03-28T12:00"}, "1 day later|With the times: 23 hours later"},
		{dateArgs{Date: "2027-03-27 12:00", Add: "1 day"}, "28 March 2027, 12:00 (UTC+02:00)"},
		{dateArgs{Date: "09:30", Until: "08:15"}, "The same day|1 hour 15 minutes earlier"},
		{dateArgs{Date: "today 09:00"}, "31 December 2026, 09:00"},
		{dateArgs{Date: "2027-01-31", Add: "1 month"}, "Sunday, 28 February 2027"},
		{dateArgs{Date: "2028-02-29", Add: "-1 year"}, "28 February 2027"},
		{dateArgs{Date: "2027-01-31", Add: "-14 months"}, "30 November 2025"},
		{dateArgs{Date: "2027-01-31", Add: "-2 weeks, 3 days"}, "14 January 2027"},
		{dateArgs{Date: "2027-01-01", Add: "1 workday"}, "Monday, 4 January 2027"},
		{dateArgs{Date: "2027-01-04", Add: "-6 working days"}, "Friday, 25 December 2026"},
		{dateArgs{Add: "90 minutes"}, "17:50"},
		{dateArgs{ToZone: "Asia/Tokyo"}, "Asia/Tokyo: Friday, 1 January 2027, 00:20 (UTC+09:00)|The clock there is 8 hours ahead"},
		{dateArgs{Date: "today", Zone: "Asia/Tokyo"}, "1 January 2027"},
		{dateArgs{Date: "2027-07-01 15:00", Zone: "America/New_York", ToZone: "Europe/Amsterdam"}, "21:00 (UTC+02:00)|6 hours ahead"},
		{dateArgs{Date: "15:00", ToZone: "America/New_York"}, "09:00 (UTC-05:00)|6 hours behind"},
		{dateArgs{ToZone: "Europe/Paris"}, "The clock there is the same"},
		{dateArgs{ToZone: "Asia/Kolkata"}, "4 hours 30 minutes ahead"},
	} {
		got, err := workOutDate(c.args, now)
		if err != nil {
			t.Errorf("%+v: %v", c.args, err)
		}
		for _, want := range strings.Split(c.want, "|") {
			if !strings.Contains(got, want) {
				t.Errorf("%+v = %q; want %q", c.args, got, want)
			}
		}
	}
	for _, c := range []struct {
		args dateArgs
		want string
	}{
		{dateArgs{Date: "2027-02-29"}, "impossible date"},
		{dateArgs{Date: "02-30"}, "impossible date"},
		{dateArgs{Date: "secret"}, "unreadable"},
		{dateArgs{Date: "2027-W53"}, "no such week"},
		{dateArgs{Date: "2027-W00"}, "no such week"},
		{dateArgs{Date: "2027-03-28 02:30"}, "does not exist"},
		{dateArgs{Add: "3 secrets"}, "unreadable amount"},
		{dateArgs{Add: "3 months secret"}, "unreadable amount"},
		{dateArgs{Add: "999999 days"}, "at most"},
		{dateArgs{Add: "9000 years"}, "years 1 to 9999"},
		{dateArgs{Date: "today", Add: "2 hours"}, "needs a time"},
		{dateArgs{Date: "today", ToZone: "UTC"}, "needs a time"},
		{dateArgs{Zone: "../secret"}, "unknown time zone"},
		{dateArgs{Add: "1 day", Until: "today"}, "not both"},
		{dateArgs{Date: strings.Repeat("1", 101)}, "too long"},
	} {
		got, err := workOutDate(c.args, now)
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%+v = %q, %v; want error with %q", c.args, got, err, c.want)
		}
	}
}

func FuzzWorkOutDate(f *testing.F) {
	f.Add("2027-W12", "2 weeks 3 days", "12-25")
	f.Add("15:00", "-5 workdays", "friday")
	now := time.Date(2026, 12, 31, 16, 20, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, date, add, until string) {
		workOutDate(dateArgs{Date: date, Add: add}, now)
		workOutDate(dateArgs{Date: date, Until: until}, now)
	})
}

// Dates work with search off, and the result reaches the browser and the chat.
func TestDatesInChat(t *testing.T) {
	call := strings.NewReplacer("web_search", dateToolName, `{\"que`, `{\"date\":\"2027-03-14\"}`).Replace(silentCallSSE)
	up, seen := scriptedUpstream(t, call, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(""))
	if !strings.Contains(out, `"result":"Sunday, 14 March 2027`) || !strings.Contains(out, "event: done") {
		t.Errorf("events:\n%s", out)
	}
	if p := seen(); len(p) != 2 || strings.Contains(roles(p[0]), "system") {
		t.Errorf("upstream calls = %v", p)
	}
	msgs := storedMessages(t, st)
	steps := msgs[len(msgs)-1].Steps
	if len(steps) != 1 || steps[0].Failed {
		t.Fatalf("steps = %+v", steps)
	}
	var pages pageReader
	pages.noteStep(steps[0])
	if pages.seen.Len() != 0 {
		t.Error("a date result counts as a seen address")
	}
}
