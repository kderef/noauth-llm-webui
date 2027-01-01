package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"simple-llm-interface/util"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxJourneys       = 4
	maxDepartures     = 15
	maxNotices        = 5
	maxNoticeRunes    = 350
	lineWindow        = 90 * time.Minute // searched when one line is asked for
	stationRadius     = 250              // metres: a station's bus stops count as part of it
	addressRadius     = 500              // metres: stops near an address
	mainStationMetres = 15000            // how far a town's main station may be from its centre
	maxWalk           = 30 * time.Minute // to the first stop, and from the last
	clearlyBetter     = 15 * time.Minute // what other transport must save to be mentioned
	transitTimeout    = 25 * time.Second

	// Transitous wants the app's name, version and a contact address in every request.
	transitUserAgent = "noauth-llm-webui/1.0 (+https://github.com/kderef/noauth-llm-webui)"
)

// Transitous needs no key, but allows only open-source, non-commercial use. Tests
// replace these.
var (
	TransitURL       = "https://api.transitous.org/api"
	transitRetryWait = time.Second
)

// Its terms ask for this link.
var transitSource = source{Title: "Public transport data by Transitous", URL: "https://transitous.org/sources/"}

type transitArgs struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Time     string `json:"time"`
	ArriveBy bool   `json:"arrive_by"`
	Line     string `json:"line"`
	Vehicle  string `json:"vehicle"`
}

// vehicleModes are the choices for args.Vehicle, in the service's terms.
var vehicleModes = map[string]string{
	"train": "HIGHSPEED_RAIL,LONG_DISTANCE,NIGHT_RAIL,REGIONAL_RAIL,SUBURBAN",
	"metro": "SUBWAY",
	"tram":  "TRAM",
	"bus":   "BUS,COACH",
	"ferry": "FERRY",
}

// spot is a stop, address or other place that the service found.
type spot struct {
	Type       string  `json:"type"` // STOP, ADDRESS or PLACE
	Name       string  `json:"name"`
	ID         string  `json:"id"`
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	Country    string  `json:"country"`
	Zone       string  `json:"tz"`
	Importance float64 `json:"importance"`
	Areas      []struct {
		Name    string `json:"name"`
		Default bool   `json:"default"`
	} `json:"areas"`
}

func (s spot) String() string {
	parts := []string{s.Name}
	for _, a := range s.Areas {
		if a.Default && !strings.Contains(s.Name, a.Name) {
			parts = append(parts, a.Name)
		}
	}
	if s.Country != "" && s.Country != "NL" {
		parts = append(parts, s.Country)
	}
	return strings.Join(parts, ", ")
}

func (s spot) coordinates() string {
	return strconv.FormatFloat(s.Lat, 'f', -1, 64) + "," + strconv.FormatFloat(s.Lon, 'f', -1, 64)
}

// param is how the journey planner wants the place.
func (s spot) param() string {
	if s.Type == "STOP" {
		return s.ID
	}
	return s.coordinates()
}

// metresTo is accurate enough for short distances.
func (s spot) metresTo(o spot) float64 {
	const degree = 111195
	dx := (s.Lon - o.Lon) * math.Cos(s.Lat*math.Pi/180)
	return degree * math.Hypot(s.Lat-o.Lat, dx)
}

type transitNotice struct {
	Header  string `json:"headerText"`
	Text    string `json:"descriptionText"`
	Periods []struct {
		Start time.Time `json:"start"`
		End   time.Time `json:"end"`
	} `json:"impactPeriod"`
}

type transitStop struct {
	Name               string          `json:"name"`
	Zone               string          `json:"tz"`
	Track              string          `json:"track"`
	ScheduledTrack     string          `json:"scheduledTrack"`
	Departure          time.Time       `json:"departure"`
	ScheduledDeparture time.Time       `json:"scheduledDeparture"`
	Cancelled          bool            `json:"cancelled"`
	Alerts             []transitNotice `json:"alerts"`
}

type transitLeg struct {
	Mode           string          `json:"mode"`
	From           transitStop     `json:"from"`
	To             transitStop     `json:"to"`
	Start          time.Time       `json:"startTime"`
	End            time.Time       `json:"endTime"`
	ScheduledStart time.Time       `json:"scheduledStartTime"`
	ScheduledEnd   time.Time       `json:"scheduledEndTime"`
	RealTime       bool            `json:"realTime"`
	Cancelled      bool            `json:"cancelled"`
	Line           string          `json:"displayName"`
	Headsign       string          `json:"headsign"`
	Agency         string          `json:"agencyName"`
	Alerts         []transitNotice `json:"alerts"`
}

type transitJourney struct {
	Seconds   int          `json:"duration"`
	Start     time.Time    `json:"startTime"`
	End       time.Time    `json:"endTime"`
	Transfers int          `json:"transfers"`
	Legs      []transitLeg `json:"legs"`
}

type transitDeparture struct {
	Place         transitStop     `json:"place"`
	Mode          string          `json:"mode"`
	RealTime      bool            `json:"realTime"`
	Line          string          `json:"displayName"`
	Headsign      string          `json:"headsign"`
	Agency        string          `json:"agencyName"`
	Cancelled     bool            `json:"cancelled"`
	TripCancelled bool            `json:"tripCancelled"`
	Alerts        []transitNotice `json:"alerts"`
}

// transitHome is where journeys start when the user names no starting point.
func transitHome() string { return strings.TrimSpace(util.EnvOr("TRANSIT_HOME", "")) }

// publicTransport plans a journey, or without a destination lists departures.
func publicTransport(ctx context.Context, args transitArgs, now time.Time) (string, []source, error) {
	ctx, cancel := context.WithTimeout(ctx, transitTimeout)
	defer cancel()
	for _, s := range []*string{&args.From, &args.To, &args.Time, &args.Line, &args.Vehicle} {
		if *s = strings.TrimSpace(*s); len(*s) > 200 {
			return "", nil, errors.New("the arguments are too long")
		}
	}
	if _, ok := vehicleModes[strings.ToLower(args.Line)]; ok {
		args.Line = "" // a kind of vehicle is no line
	}
	modes := vehicleModes[strings.ToLower(args.Vehicle)]
	if args.Vehicle != "" && modes == "" {
		return "", nil, errors.New("vehicle must be train, metro, tram, bus or ferry")
	}
	note := ""
	switch strings.ToLower(args.From) {
	case "unknown", "onbekend", "home", "thuis":
		args.From = ""
	}
	if args.From == "" {
		if args.From = transitHome(); args.From == "" {
			return "", nil, errors.New("the starting point is not known; don't guess, ask the user where they leave from")
		}
		note = "The user named no starting point, so this is from their usual one.\n"
	}
	from, err := findSpot(ctx, args.From)
	if err != nil {
		return "", nil, fmt.Errorf("starting point: %w", err)
	}
	now = now.In(zoneOr(from.Zone, now.Location()))
	when, assumed, err := travelTime(args.Time, now)
	if err != nil {
		return "", nil, err
	}
	if assumed {
		note += "No time of day was given, so 09:00 was used.\n"
	}

	var text string
	if args.To == "" {
		text, err = departures(ctx, from, args.Line, modes, when, now)
	} else {
		var to spot
		if to, err = findSpot(ctx, args.To); err != nil {
			return "", nil, fmt.Errorf("destination: %w", err)
		}
		// The model often fills in the destination's own town when the user names no
		// starting point: from Enschede to Enschede Centraal.
		if samePlace(from, to, args) {
			err := errors.New("the starting point and destination are the same; if the user did not say where they leave from, ask them")
			if transitHome() == "" {
				return "", nil, err
			}
			if from, err = findSpot(ctx, transitHome()); err != nil {
				return "", nil, fmt.Errorf("starting point: %w", err)
			}
			if samePlace(from, to, transitArgs{}) {
				return "", nil, errors.New("the user's usual starting point is the destination itself")
			}
			note += "The starting point given was the destination itself, so this is from the user's usual one.\n"
		}
		text, err = journeys(ctx, from, to, modes, when, args.ArriveBy, now)
	}
	if err != nil {
		return "", nil, err
	}
	return note + text, []source{transitSource}, nil
}

func samePlace(from, to spot, args transitArgs) bool {
	return from.param() == to.param() ||
		args.From != "" && startsWithWord(args.To, args.From) && from.metresTo(to) < 500
}

func zoneOr(name string, fallback *time.Location) *time.Location {
	if name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return fallback
}

// dutchDays are here because the model sometimes copies the user's word.
var dutchDays = map[string]string{
	"nu": "now", "vandaag": "today", "vanavond": "today", "morgen": "tomorrow", "maandag": "monday", "dinsdag": "tuesday",
	"woensdag": "wednesday", "donderdag": "thursday", "vrijdag": "friday", "zaterdag": "saturday", "zondag": "sunday",
}

// travelTime reads a time, or a day with or without one. A time alone that has
// passed means tomorrow. assumed reports that only a day was given.
func travelTime(s string, now time.Time) (t time.Time, assumed bool, err error) {
	bad := errors.New("unreadable time; write 15:00, tomorrow 15:00, friday 15:00 or 2027-03-14 15:00, or leave it out for now")
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.In(now.Location()), false, nil
	}
	if first, rest, _ := strings.Cut(s, " "); dutchDays[strings.ToLower(first)] != "" {
		s = strings.TrimSpace(dutchDays[strings.ToLower(first)] + " " + rest)
	}
	day, clock := s, ""
	if i := strings.LastIndexAny(s, " T"); i >= 0 && strings.Contains(s[i:], ":") {
		day, clock = strings.TrimSpace(s[:i]), s[i+1:]
	} else if strings.Contains(s, ":") {
		day, clock = "", s
	}
	if clock == "" {
		m, err := parseMoment(day, now)
		if err != nil {
			return t, false, bad
		}
		if m.timed {
			return m.Time, false, nil
		}
		if dayOf(now).Equal(m.Time) {
			return now, false, nil
		}
		return time.Date(m.Year(), m.Month(), m.Day(), 9, 0, 0, 0, now.Location()), true, nil
	}
	c, err := time.Parse("15:04", clock)
	if err != nil {
		if c, err = time.Parse(time.TimeOnly, clock); err != nil {
			return t, false, bad
		}
	}
	date := dayOf(now)
	if day != "" {
		m, err := parseMoment(day, now)
		if err != nil || m.timed {
			return t, false, bad
		}
		date = m.Time
	}
	at := func(add int) time.Time {
		return time.Date(date.Year(), date.Month(), date.Day()+add, c.Hour(), c.Minute(), 0, 0, now.Location())
	}
	if t = at(0); day == "" && t.Before(now.Add(-10*time.Minute)) {
		t = at(1)
	}
	return t, false, nil
}

var (
	dutchPostcode = regexp.MustCompile(`(?i)^\d{4} ?[a-z]{2}$`)
	stationWord   = regexp.MustCompile(`(?i)^station | (centraal|cs) station$`)
	centralShort  = regexp.MustCompile(`(?i) cs$`)
)

// findSpot looks up a stop, address or place. For a town it takes the main station:
// the service would start with a walk from the town's centre.
func findSpot(ctx context.Context, name string) (spot, error) {
	if dutchPostcode.MatchString(name) {
		return spot{}, errors.New("postcodes can't be looked up; use a stop, or a street and town")
	}
	name = stationWord.ReplaceAllStringFunc(name, func(m string) string {
		if strings.HasPrefix(m, " ") {
			return " Centraal"
		}
		return ""
	})
	name = centralShort.ReplaceAllString(name, " Centraal")
	if strings.EqualFold(name, "Den Bosch") {
		name = "'s-Hertogenbosch" // its stops only have this name
	}
	var found []spot
	err := getTransitJSON(ctx, "/v1/geocode", url.Values{
		"text": {name}, "language": {"nl"}, "numResults": {"20"},
		"place": {"52.1,5.3"}, "placeBias": {"2"}, // the Netherlands first
	}, &found)
	if err != nil {
		return spot{}, err
	}
	if len(found) == 0 {
		return spot{}, errors.New("no such stop or place found; use the official name of the stop or station with its town, or a street and town")
	}
	best := found[0]
	if best.Type != "PLACE" || !strings.EqualFold(best.Name, name) {
		return best, nil
	}
	station := best
	for _, s := range found {
		if s.Type == "STOP" && startsWithWord(s.Name, name) && s.Importance > station.Importance &&
			s.metresTo(best) < mainStationMetres {
			station = s
		}
	}
	return station, nil
}

func startsWithWord(s, word string) bool {
	return len(s) >= len(word) && strings.EqualFold(s[:len(word)], word) &&
		(len(s) == len(word) || strings.ContainsRune(" ,-(", rune(s[len(word)])))
}

func journeys(ctx context.Context, from, to spot, modes string, when time.Time, arriveBy bool, now time.Time) (string, error) {
	q := url.Values{
		"fromPlace": {from.param()}, "toPlace": {to.param()},
		"time": {when.UTC().Format(time.RFC3339)}, "arriveBy": {strconv.FormatBool(arriveBy)},
		"numItineraries": {strconv.Itoa(maxJourneys + 1)}, "detailedLegs": {"false"}, "language": {"nl"},
	}
	if modes != "" {
		q.Set("transitModes", modes)
	}
	// By default at most 15 minutes, too short for a station without taking the bus.
	q.Set("maxPreTransitTime", strconv.Itoa(int(maxWalk.Seconds())))
	q.Set("maxPostTransitTime", strconv.Itoa(int(maxWalk.Seconds())))
	type plan struct {
		Direct []transitJourney `json:"direct"` // on foot
		Found  []transitJourney `json:"itineraries"`
	}
	var data, all plan
	if err := getTransitJSON(ctx, "/v6/plan", q, &data); err != nil {
		return "", err
	}
	if modes != "" { // an extra: without it the answer is still good
		q.Del("transitModes")
		if err := getTransitJSON(ctx, "/v6/plan", q, &all); err != nil {
			all = plan{}
		}
	}

	var sb strings.Builder
	goal := "leaving from"
	if arriveBy {
		goal = "arriving by"
	}
	fmt.Fprintf(&sb, "Public transport from %s to %s, %s %s. It is now %s. All times are local.\n",
		from, to, goal, longTime(when), longTime(now))
	for _, d := range data.Direct {
		if len(d.Legs) == 1 && d.Legs[0].Mode == "WALK" {
			fmt.Fprintf(&sb, "\nOn foot all the way: %s\n", minutes(time.Duration(d.Seconds)*time.Second))
			break
		}
	}
	found := sensible(data.Found)
	better, gain := betterJourney(found, sensible(all.Found), arriveBy)
	if len(found) == 0 && better == nil {
		sb.WriteString("\nNo public transport found around that time.")
		return sb.String(), nil
	}
	if len(found) > maxJourneys {
		if arriveBy { // earliest first, so the last ones fit best
			found = found[len(found)-maxJourneys:]
		} else {
			found = found[:maxJourneys]
		}
	}
	var notices noticeList
	if len(found) == 0 {
		sb.WriteString("\nNothing found with only the kind of transport asked for.\n")
	}
	for i, j := range found {
		fmt.Fprintf(&sb, "\nOption %d: %s\n", i+1, j.describe(from, to, now.Location()))
	}
	if better != nil {
		fmt.Fprintf(&sb, "\nBetter with other transport%s, so tell the user about this one too: %s\n",
			gain, better.describe(from, to, now.Location()))
		found = append(found, *better)
	}
	for _, j := range found {
		for _, leg := range j.Legs {
			for _, alerts := range [][]transitNotice{leg.Alerts, leg.From.Alerts, leg.To.Alerts} {
				notices.add(alerts, leg.Start, leg.End)
			}
		}
	}
	sb.WriteString(notices.String())
	sb.WriteString("\nFares are not known.")
	return sb.String(), nil
}

// betterJourney returns the best of others if it clearly beats the best of found, and
// by how much. When arriving by some time, the best leaves last; else it arrives first.
func betterJourney(found, others []transitJourney, arriveBy bool) (*transitJourney, string) {
	if len(others) == 0 {
		return nil, ""
	}
	compare := func(a, b transitJourney) int { return a.End.Compare(b.End) }
	if arriveBy {
		compare = func(a, b transitJourney) int { return b.Start.Compare(a.Start) }
	}
	best := slices.MinFunc(others, compare)
	if len(found) == 0 {
		return &best, ""
	}
	asked := slices.MinFunc(found, compare)
	gain, what, how := asked.End.Sub(best.End), "arrives", "earlier"
	if arriveBy {
		gain, what, how = best.Start.Sub(asked.Start), "leaves", "later"
	}
	if gain < clearlyBetter {
		return nil, ""
	}
	return &best, fmt.Sprintf(" (%s %s %s)", what, minutes(gain), how)
}

// sensible drops journeys that take far longer than the quickest, such as one with
// a night's wait for a coach.
func sensible(found []transitJourney) []transitJourney {
	if len(found) == 0 {
		return nil
	}
	quickest := slices.MinFunc(found, func(a, b transitJourney) int { return a.Seconds - b.Seconds }).Seconds
	return slices.DeleteFunc(found, func(j transitJourney) bool { return j.Seconds > 2*quickest+3600 })
}

func (j transitJourney) describe(from, to spot, zone *time.Location) string {
	endZone := zoneOr(to.Zone, zone)
	changes := "no changes"
	if j.Transfers > 0 {
		changes = count(j.Transfers, "change")
	}
	end := j.End.In(endZone).Format("15:04")
	if a, b := j.Start.In(zone), j.End.In(endZone); a.YearDay() != b.YearDay() {
		end = longTime(b)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s to %s, %s, %s", longTime(j.Start.In(zone)), end, minutes(j.End.Sub(j.Start)), changes)
	for _, leg := range j.Legs {
		a, b := leg.From.Name, leg.To.Name
		if a == "START" {
			a = from.Name
		}
		if b == "END" {
			b = to.Name
		}
		if leg.Mode == "WALK" {
			if d := leg.End.Sub(leg.Start); a == b {
				fmt.Fprintf(&sb, "\n- change at %s", a)
			} else if d >= time.Minute {
				fmt.Fprintf(&sb, "\n- walk %s from %s to %s", minutes(d), a, b)
			}
			continue
		}
		fmt.Fprintf(&sb, "\n- %s%s from %s%s, arrives %s at %s%s (%s)",
			vehicle(leg.Mode, leg.Line, leg.Headsign, leg.Agency),
			" leaves "+liveTime(leg.Start, leg.ScheduledStart, zoneOr(leg.From.Zone, zone)), a, platform(leg.From),
			liveTime(leg.End, leg.ScheduledEnd, zoneOr(leg.To.Zone, endZone)), b, platform(leg.To), liveness(leg.RealTime))
		if leg.Cancelled || leg.From.Cancelled || leg.To.Cancelled {
			sb.WriteString(" CANCELLED")
		}
	}
	return sb.String()
}

func departures(ctx context.Context, from spot, line, modes string, when, now time.Time) (string, error) {
	q := url.Values{
		"time": {when.UTC().Format(time.RFC3339)}, "n": {strconv.Itoa(maxDepartures)}, "language": {"nl"},
	}
	if from.Type == "STOP" {
		q.Set("stopId", from.ID)
		q.Set("radius", strconv.Itoa(stationRadius))
	} else {
		q.Set("center", from.coordinates())
		q.Set("radius", strconv.Itoa(addressRadius))
	}
	if modes != "" {
		q.Set("mode", modes)
	}
	if line != "" { // the service can't filter by line
		q.Set("window", strconv.Itoa(int(lineWindow.Seconds())))
	}
	var data struct {
		Found []transitDeparture `json:"stopTimes"`
	}
	if err := getTransitJSON(ctx, "/v6/stoptimes", q, &data); err != nil {
		return "", err
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Departures from %s, from %s. It is now %s. All times are local.\n", from, longTime(when), longTime(now))
	var notices noticeList
	var others []string
	listed, day := 0, ""
	for _, d := range data.Found {
		if line != "" && !sameLine(d.Line, line) {
			if !slices.Contains(others, d.Line) {
				others = append(others, d.Line)
			}
			continue
		}
		if listed++; listed > maxDepartures {
			break
		}
		at := d.Place.Departure.In(zoneOr(d.Place.Zone, now.Location()))
		if s := at.Format("Monday 2 January"); s != day {
			day = s
			sb.WriteString("\n")
			sb.WriteString(day)
			sb.WriteString(":\n")
		}
		stop := ""
		if d.Place.Name != from.Name {
			stop = " from stop " + d.Place.Name
		}
		fmt.Fprintf(&sb, "- %s %s%s%s (%s)", liveTime(d.Place.Departure, d.Place.ScheduledDeparture, at.Location()),
			vehicle(d.Mode, d.Line, d.Headsign, d.Agency), stop, platform(d.Place), liveness(d.RealTime))
		if d.Cancelled || d.TripCancelled || d.Place.Cancelled {
			sb.WriteString(" CANCELLED")
		}
		sb.WriteString("\n")
		notices.add(d.Alerts, d.Place.Departure, d.Place.Departure)
		notices.add(d.Place.Alerts, d.Place.Departure, d.Place.Departure)
	}
	if listed == 0 {
		if line == "" {
			sb.WriteString("\nNone found.")
			return sb.String(), nil
		}
		fmt.Fprintf(&sb, "\nThat line does not leave here within %s.", minutes(lineWindow))
		if len(others) > 0 {
			sb.WriteString(" Lines that do: ")
			sb.WriteString(strings.Join(others[:min(len(others), 40)], ", "))
		}
		return sb.String(), nil
	}
	sb.WriteString(notices.String())
	return strings.TrimSpace(sb.String()), nil
}

// sameLine compares line names loosely: "lijn 8", "Bus 8" and "8" are the same.
func sameLine(have, want string) bool {
	words := strings.Fields(strings.ToLower(want))
	for _, w := range []string{"line", "lijn", "bus", "tram", "metro", "train", "trein"} {
		if len(words) > 1 && words[0] == w {
			words = words[1:]
		}
	}
	return strings.EqualFold(strings.ReplaceAll(have, " ", ""), strings.Join(words, ""))
}

// noticeList collects the disruption notices that apply at the time of travel, each
// once: the service also sends those for weeks ahead.
type noticeList []string

func (l *noticeList) add(alerts []transitNotice, from, to time.Time) {
	for _, a := range alerts {
		applies := len(a.Periods) == 0
		for _, p := range a.Periods {
			if !p.Start.After(to) && (p.End.IsZero() || !p.End.Before(from)) {
				applies = true
			}
		}
		text := a.Header + ": " + a.Text
		if strings.HasPrefix(a.Text, strings.TrimRight(a.Header, "….")) {
			text = a.Text // the header is only its beginning
		}
		text = strings.Join(strings.Fields(text), " ")
		text = util.TruncateRunes(strings.Trim(text, ": "), maxNoticeRunes)
		if applies && text != "" && len(*l) < maxNotices && !slices.Contains(*l, text) {
			*l = append(*l, text)
		}
	}
}

func (l noticeList) String() string {
	if len(l) == 0 {
		return ""
	}
	return "\nNotices from the transport companies:\n- " + strings.Join(l, "\n- ") + "\n"
}

func vehicle(mode, line, headsign, agency string) string {
	name := map[string]string{
		"SUBWAY": "metro", "TRAM": "tram", "BUS": "bus", "COACH": "coach", "FERRY": "ferry", "AIRPLANE": "flight",
		"HIGHSPEED_RAIL": "high-speed train", "NIGHT_RAIL": "night train", "LONG_DISTANCE": "train",
		"REGIONAL_RAIL": "train", "REGIONAL_FAST_RAIL": "train", "SUBURBAN": "train",
	}[mode]
	if name == "" {
		name = strings.ToLower(strings.ReplaceAll(mode, "_", " "))
	}
	if line != "" {
		name += " " + line
	}
	if agency != "" {
		name += " (" + agency + ")"
	}
	if headsign != "" {
		name += " towards " + headsign
	}
	return name
}

func platform(s transitStop) string {
	if s.Track == "" {
		return ""
	}
	text := " platform " + s.Track
	if s.ScheduledTrack != "" && s.ScheduledTrack != s.Track {
		text += " (changed from " + s.ScheduledTrack + ")"
	}
	return text
}

// liveTime spells out a delay, so that the model needn't subtract.
func liveTime(actual, planned time.Time, zone *time.Location) string {
	text := actual.In(zone).Format("15:04")
	late := actual.Truncate(time.Minute).Sub(planned.Truncate(time.Minute))
	if planned.IsZero() || late == 0 {
		return text
	}
	word := "late"
	if late < 0 {
		late, word = -late, "early"
	}
	return fmt.Sprintf("%s (%s %s, planned %s)", text, minutes(late), word, planned.In(zone).Format("15:04"))
}

func liveness(live bool) string {
	if live {
		return "live"
	}
	return "timetable only"
}

func longTime(t time.Time) string { return t.Format("Monday 2 January 2006 15:04") }

func minutes(d time.Duration) string {
	m := int(d.Round(time.Minute).Minutes())
	if m == 0 {
		return "0 minutes"
	}
	return joinCounts(m/60, "hour", m%60, "minute")
}

// getTransitJSON tries twice when the service fails for a moment.
func getTransitJSON(ctx context.Context, path string, q url.Values, out any) error {
	retry, err := getTransitOnce(ctx, path, q, out)
	if !retry {
		return err
	}
	select {
	case <-ctx.Done():
		return err
	case <-time.After(transitRetryWait):
	}
	_, err = getTransitOnce(ctx, path, q, out)
	return err
}

func getTransitOnce(ctx context.Context, path string, q url.Values, out any) (retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, TransitURL+path+"?"+q.Encode(), nil)
	if err != nil {
		return false, errors.New("the public transport service address is invalid")
	}
	req.Header.Set("User-Agent", transitUserAgent)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("get_public_transport: %s: %v", path, errors.Unwrap(err)) // without the address, which holds the places
		return true, errors.New("the public transport service is not reachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("get_public_transport: %s returned %d", path, resp.StatusCode)
		return resp.StatusCode >= 500, fmt.Errorf("the public transport service returned an error (%d)", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		log.Printf("get_public_transport: bad response: %v", err)
		return false, errors.New("the public transport service sent an unreadable response")
	}
	return false, nil
}
