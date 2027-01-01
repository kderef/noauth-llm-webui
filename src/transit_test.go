package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	townJSON    = `{"type":"PLACE","name":"Utrecht","lat":52.09,"lon":5.12,"country":"NL","tz":"Europe/Amsterdam"}`
	stationJSON = `{"type":"STOP","name":"Utrecht Centraal","id":"uc","lat":52.089,"lon":5.11,"country":"NL","tz":"Europe/Amsterdam","importance":0.03}`
	minorJSON   = `{"type":"STOP","name":"Utrecht, Neude","id":"neude","lat":52.09,"lon":5.12,"country":"NL","importance":0.001}`
	farJSON     = `{"type":"STOP","name":"Utrecht Avenue","id":"far","lat":40,"lon":-74,"country":"US","importance":0.9}`
	addressJSON = `{"type":"ADDRESS","name":"Domplein 1","id":"","lat":52.1,"lon":5.2,"country":"NL","tz":"Europe/Amsterdam","areas":[{"name":"Utrecht","default":true}]}`

	noticesJSON = `[{"headerText":"No trains tonight","descriptionText":"After 20:00","impactPeriod":[{"start":"2026-12-31T00:00:00Z","end":"2027-01-01T08:00:00Z"}]},
		{"headerText":"Works in February","impactPeriod":[{"start":"2027-02-01T00:00:00Z","end":"2027-02-02T00:00:00Z"}]}]`
	trainJSON = `{"duration":3600,"startTime":"2026-12-31T16:14:00Z","endTime":"2026-12-31T17:22:00Z","transfers":0,"legs":[
		{"mode":"WALK","from":{"name":"START"},"to":{"name":"Utrecht Centraal"},"startTime":"2026-12-31T16:14:00Z","endTime":"2026-12-31T16:20:00Z"},
		{"mode":"REGIONAL_RAIL","displayName":"IC30","headsign":"Den Haag Centraal","agencyName":"NS","realTime":true,
		"from":{"name":"Utrecht Centraal","tz":"Europe/Brussels","track":"20","scheduledTrack":"18","alerts":` + noticesJSON + `},
		"to":{"name":"Den Haag Centraal","tz":"Europe/Brussels","track":"6","scheduledTrack":"6","alerts":` + noticesJSON + `},
		"startTime":"2026-12-31T16:20:00Z","scheduledStartTime":"2026-12-31T16:20:00Z",
		"endTime":"2026-12-31T17:22:00Z","scheduledEndTime":"2026-12-31T17:17:00Z"}]}`
	overnightJSON = `{"duration":31000,"startTime":"2026-12-31T16:00:00Z","endTime":"2027-01-01T01:00:00Z","legs":[]}`
)

var transitNow = time.Date(2026, 12, 31, 16, 12, 0, 0, time.UTC)

// fakeTransit answers lookups from places (by search text) and records all other
// requests.
func fakeTransit(t *testing.T, places map[string]string, answer string) *[]url.Values {
	t.Helper()
	var asked []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != transitUserAgent {
			t.Errorf("User-Agent = %q", r.Header.Get("User-Agent"))
		}
		if q := r.URL.Query(); r.URL.Path == "/v1/geocode" {
			fmt.Fprintf(w, "[%s]", places[q.Get("text")])
		} else {
			asked = append(asked, q)
			fmt.Fprint(w, answer)
		}
	}))
	t.Cleanup(srv.Close)
	old := transitURL
	transitURL = srv.URL
	t.Cleanup(func() { transitURL = old })
	return &asked
}

func TestTransitFindsSpot(t *testing.T) {
	fakeTransit(t, map[string]string{
		"Utrecht":          townJSON + "," + minorJSON + "," + farJSON + "," + stationJSON,
		"Utrecht Centraal": stationJSON,
		"Domplein 1":       addressJSON + "," + stationJSON,
		"'s-Hertogenbosch": minorJSON,
	}, "")
	for in, want := range map[string]string{
		"Utrecht":                  "uc",
		"station Utrecht":          "uc",
		"Utrecht CS":               "uc",
		"Utrecht Centraal Station": "uc",
		"Domplein 1":               "52.1,5.2",
		"den bosch":                "neude",
	} {
		if got, err := findSpot(t.Context(), in); err != nil || got.param() != want {
			t.Errorf("%q = %q, %v", in, got.param(), err)
		}
	}
	for _, in := range []string{"3511 AB", "Nowhere"} {
		if _, err := findSpot(t.Context(), in); err == nil {
			t.Errorf("%q was found", in)
		}
	}
}

func TestTransitTime(t *testing.T) {
	zone, _ := time.LoadLocation("Europe/Amsterdam")
	now := transitNow.In(zone) // Thursday 17:12
	for in, want := range map[string]string{
		"":                          "2026-12-31 17:12",
		"now":                       "2026-12-31 17:12",
		"today":                     "2026-12-31 17:12",
		"18:00":                     "2026-12-31 18:00",
		"9:00":                      "2027-01-01 09:00",
		"today 09:00":               "2026-12-31 09:00",
		"tomorrow 08:30":            "2027-01-01 08:30",
		"Morgen 08:30":              "2027-01-01 08:30",
		"Friday 08:30":              "2027-01-01 08:30",
		"saturday":                  "2027-01-02 09:00",
		"2027-07-01 08:30":          "2027-07-01 08:30",
		"2027-07-01T08:30:00":       "2027-07-01 08:30",
		"2027-01-02T08:00:00Z":      "2027-01-02 09:00",
		"2027-01-02T08:00:00+01:00": "2027-01-02 08:00",
	} {
		got, assumed, err := travelTime(in, now)
		if err != nil || got.Format("2006-01-02 15:04") != want || assumed != (in == "saturday") {
			t.Errorf("%q = %v, %v, %v", in, got, assumed, err)
		}
	}
	for _, in := range []string{"soon", "25:00", "soon 09:00"} {
		if _, _, err := travelTime(in, now); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

func TestTransitJourney(t *testing.T) {
	places := map[string]string{"Utrecht": stationJSON, "Domplein 1": addressJSON}
	asked := fakeTransit(t, places, `{"direct":[],"itineraries":[`+trainJSON+`,`+overnightJSON+`]}`)
	got, sources, err := publicTransport(t.Context(), transitArgs{From: "Domplein 1", To: "Utrecht", Time: "18:00", ArriveBy: true, Vehicle: "train"}, transitNow)
	if err != nil || len(sources) != 1 {
		t.Fatal(err, sources)
	}
	for _, want := range []string{
		"from Domplein 1, Utrecht to Utrecht Centraal, arriving by Thursday 31 December 2026 18:00.",
		"Option 1: Thursday 31 December 2026 17:14 to 18:22, 1 hour 8 minutes, no changes\n",
		"- walk 6 minutes from Domplein 1 to Utrecht Centraal\n",
		"- train IC30 (NS) towards Den Haag Centraal leaves 17:20 from Utrecht Centraal platform 20 (changed from 18), " +
			"arrives 18:22 (5 minutes late, planned 18:17) at Den Haag Centraal platform 6 (live)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Count(got, "No trains tonight: After 20:00") != 1 || strings.Contains(got, "February") {
		t.Errorf("notices:\n%s", got)
	}
	if strings.Contains(got, "Option 2") {
		t.Errorf("the overnight journey was kept:\n%s", got)
	}
	q := (*asked)[0]
	if q.Get("time") != "2026-12-31T17:00:00Z" || q.Get("arriveBy") != "true" || !strings.Contains(q.Get("transitModes"), "REGIONAL_RAIL") {
		t.Errorf("asked %v", q)
	}
}

func TestTransitDepartures(t *testing.T) {
	bus := func(line, more string) string {
		return fmt.Sprintf(`{"mode":"BUS","displayName":%q,"headsign":"Lunetten","place":{"name":"Utrecht, CS","track":"D5",
			"departure":"2026-12-31T16:20:00Z","scheduledDeparture":"2026-12-31T16:20:00Z"}%s}`, line, more)
	}
	asked := fakeTransit(t, map[string]string{"Utrecht": stationJSON}, `{"stopTimes":[`+bus("8", `,"tripCancelled":true`)+`,`+bus("28", "")+`]}`)
	got, _, err := publicTransport(t.Context(), transitArgs{From: "Utrecht", Line: "lijn 8"}, transitNow)
	if err != nil || !strings.Contains(got, "- 17:20 bus 8 towards Lunetten from stop Utrecht, CS platform D5 (timetable only) CANCELLED") ||
		strings.Contains(got, "bus 28") {
		t.Errorf("departures = %v\n%s", err, got)
	}
	if q := (*asked)[0]; q.Get("stopId") != "uc" || q.Get("window") != "5400" {
		t.Errorf("asked %v", q)
	}
	got, _, err = publicTransport(t.Context(), transitArgs{From: "Utrecht", Line: "5"}, transitNow)
	if err != nil || !strings.Contains(got, "Lines that do: 8, 28") {
		t.Errorf("unknown line = %v\n%s", err, got)
	}
}

func TestTransitNotices(t *testing.T) {
	var l noticeList
	l.add([]transitNotice{{Header: "Last buses at…", Text: "Last buses at 20:00."}, {Header: "Works", Text: "No trains."}, {Header: "Only this"}}, transitNow, transitNow)
	if got := strings.Join(l, "|"); got != "Last buses at 20:00.|Works: No trains.|Only this" {
		t.Errorf("notices = %q", got)
	}
}

func TestTransitHome(t *testing.T) {
	asked := fakeTransit(t, map[string]string{"Utrecht": stationJSON}, `{"stopTimes":[]}`)
	t.Setenv("TRANSIT_HOME", "")
	if _, _, err := publicTransport(t.Context(), transitArgs{From: "unknown", To: "Utrecht"}, transitNow); err == nil || !strings.Contains(err.Error(), "ask the user") {
		t.Errorf("without a home: %v", err)
	}
	t.Setenv("TRANSIT_HOME", "Utrecht")
	if _, _, err := publicTransport(t.Context(), transitArgs{From: "unknown", To: "Utrecht"}, transitNow); err == nil || !strings.Contains(err.Error(), "is the destination itself") {
		t.Errorf("journey to its own start: %v", err)
	}
	if got, _, err := publicTransport(t.Context(), transitArgs{}, transitNow); err != nil || !strings.HasPrefix(got, "The user named no starting point") || len(*asked) != 1 {
		t.Errorf("home = %q, %v", got, err)
	}
}

func TestTransitToolKnowsHome(t *testing.T) {
	for home, want := range map[string]string{"": "leave from: unknown", "Domplein 1": "leave from: home"} {
		t.Setenv("TRANSIT_HOME", home)
		if got := fmt.Sprint(transitTool()); !strings.Contains(got, want) || strings.Contains(got, "Domplein") {
			t.Errorf("home %q: %s", home, got)
		}
	}
}

func TestTransitStartIsDestination(t *testing.T) {
	asked := fakeTransit(t, map[string]string{
		"Utrecht": townJSON + "," + stationJSON, "Utrecht Centraal": strings.Replace(stationJSON, `"uc"`, `"uc2"`, 1), "Domplein": addressJSON,
	}, `{"itineraries":[]}`)
	args := transitArgs{From: "Utrecht", To: "Utrecht Centraal", Line: "bus"}
	t.Setenv("TRANSIT_HOME", "")
	if _, _, err := publicTransport(t.Context(), args, transitNow); err == nil || !strings.Contains(err.Error(), "ask them") {
		t.Errorf("without a home: %v", err)
	}
	t.Setenv("TRANSIT_HOME", "Domplein")
	got, _, err := publicTransport(t.Context(), args, transitNow)
	if err != nil || len(*asked) != 1 || (*asked)[0].Get("fromPlace") != "52.1,5.2" || !strings.Contains(got, "was the destination itself") {
		t.Errorf("with a home: %v, asked %v\n%s", err, *asked, got)
	}
}

func TestTransitBetterJourney(t *testing.T) {
	at := func(start, end int) transitJourney {
		return transitJourney{Start: transitNow.Add(time.Duration(start) * time.Minute), End: transitNow.Add(time.Duration(end) * time.Minute)}
	}
	bus := []transitJourney{at(0, 60), at(10, 70)}
	for _, c := range []struct {
		found, others []transitJourney
		arriveBy      bool
		want          string
		start         int
	}{
		{bus, []transitJourney{at(5, 40), at(20, 65)}, false, " (arrives 20 minutes earlier)", 5},
		{bus, []transitJourney{at(5, 46)}, false, "", -1},
		{bus, []transitJourney{at(5, 40), at(55, 80)}, true, " (leaves 45 minutes later)", 55},
		{bus, []transitJourney{at(20, 30)}, true, "", -1},
		{bus, nil, true, "", -1},
		{nil, []transitJourney{at(5, 40)}, false, "", 5},
	} {
		got, gain := betterJourney(c.found, c.others, c.arriveBy)
		if gain != c.want || (got == nil) != (c.start < 0) || got != nil && !got.Start.Equal(at(c.start, 0).Start) {
			t.Errorf("%+v = %v, %q", c, got, gain)
		}
	}
}

func TestTransitRetries(t *testing.T) {
	oldURL, oldWait := transitURL, transitRetryWait
	t.Cleanup(func() { transitURL, transitRetryWait = oldURL, oldWait })
	transitRetryWait = 0
	for status, want := range map[int]int{503: 2, 429: 1} {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.WriteHeader(status)
		}))
		transitURL = srv.URL
		_, err := findSpot(t.Context(), "Utrecht")
		srv.Close()
		if err == nil || calls != want {
			t.Errorf("status %d: %d calls, err %v", status, calls, err)
		}
	}
}

func TestTransitInChat(t *testing.T) {
	fakeTransit(t, map[string]string{"Utrecht": stationJSON, "Domplein": addressJSON}, `{"itineraries":[`+trainJSON+`]}`)
	call := strings.NewReplacer("web_search", transitToolName, `{\"que`, `{\"from\":\"Domplein\",\"to\":\"Utrecht\"}`).Replace(silentCallSSE)
	up, seen := scriptedUpstream(t, call, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(`,"web_search":true`))
	if !strings.Contains(out, "transitous.org") || !strings.Contains(out, "event: done") {
		t.Errorf("events:\n%s", out)
	}
	if p := seen(); len(p) != 2 || !strings.Contains(fmt.Sprint(p[1]["messages"]), "IC30") {
		t.Errorf("upstream calls = %v", p)
	}
}
