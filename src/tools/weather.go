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
	"simple-llm-interface/util"
	"strconv"
	"strings"
	"time"
)

const (
	forecastDays   = 10
	forecastHours  = 12 // listed one by one; later hours are summed up per part of the day
	weatherTimeout = 15 * time.Second
)

// Open-Meteo needs no key. Tests replace these.
var (
	weatherRetryWait = time.Second

	GeocodeURL  = "https://geocoding-api.open-meteo.com/v1/search"
	ForecastURL = "https://api.open-meteo.com/v1/forecast"
)

// Its licence asks for a link.
var weatherSource = source{Title: "Weather data by Open-Meteo.com", URL: "https://open-meteo.com/"}

type place struct {
	Name        string  `json:"name"`
	Region      string  `json:"admin1"`
	District    string  `json:"admin2"`
	Country     string  `json:"country"`
	CountryCode string  `json:"country_code"`
	Latitude    float64 `json:"latitude"`
	Longitude   float64 `json:"longitude"`
	Population  int     `json:"population"`
}

func (p place) String() string {
	parts := []string{p.Name}
	for _, s := range []string{p.Region, p.Country} {
		if s != "" && s != p.Name {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, ", ")
}

// in reports whether the place lies in the given region or country.
func (p place) in(area string) bool {
	if strings.EqualFold(p.CountryCode, area) {
		return true
	}
	area = strings.ToLower(area)
	for _, s := range []string{p.Region, p.District, p.Country} {
		if strings.Contains(strings.ToLower(s), area) {
			return true
		}
	}
	return false
}

// homePlace is where the weather is wanted when the user names no place.
func homePlace() string { return strings.TrimSpace(util.EnvOr("WEATHER_HOME", "")) }

// weather returns the current weather and forecast as text for the model.
func weather(ctx context.Context, name, country string) (string, []source, error) {
	ctx, cancel := context.WithTimeout(ctx, weatherTimeout)
	defer cancel()
	name, country = strings.TrimSpace(name), strings.TrimSpace(country)
	atHome := name == ""
	if atHome {
		if name, country = homePlace(), ""; name == "" {
			return "", nil, errors.New("the user's town is not known; don't guess, ask which town they mean")
		}
	}
	p, err := findPlace(ctx, name, country)
	if err != nil {
		return "", nil, err
	}
	var f forecast
	err = getWeatherJSON(ctx, ForecastURL, url.Values{
		"latitude":      {strconv.FormatFloat(p.Latitude, 'f', -1, 64)},
		"longitude":     {strconv.FormatFloat(p.Longitude, 'f', -1, 64)},
		"timezone":      {"auto"},
		"forecast_days": {strconv.Itoa(forecastDays)},
		"current":       {"temperature_2m,apparent_temperature,relative_humidity_2m,weather_code,wind_speed_10m,wind_direction_10m,wind_gusts_10m"},
		"hourly":        {"temperature_2m,precipitation,precipitation_probability,weather_code,wind_speed_10m"},
		"daily":         {"temperature_2m_max,temperature_2m_min,wind_gusts_10m_max,uv_index_max,sunrise,sunset"},
	}, &f)
	if err != nil {
		return "", nil, err
	}
	text, err := f.format(p)
	if err != nil {
		log.Printf("get_weather: %v", err)
		return "", nil, errors.New("the weather service sent an unreadable response")
	}
	if atHome {
		text = "The user named no place, so this is for the town where they live.\n" + text
	}
	return text, []source{weatherSource}, nil
}

// findPlace looks up a town, optionally written as "town, region or country".
// The service matches names in one language only: in English "Den Haag" is just a
// village in South Africa, in Dutch "Cologne" is one in Italy. So both are asked,
// and the larger of the two best matches wins.
func findPlace(ctx context.Context, name, country string) (place, error) {
	town, area, _ := strings.Cut(name, ",")
	town, area = strings.TrimSpace(town), strings.TrimSpace(area)
	var best place
	found := false
	for _, lang := range []string{"en", "nl"} {
		q := url.Values{"name": {town}, "count": {"20"}, "language": {lang}}
		if country != "" {
			q.Set("countryCode", strings.ToUpper(country))
		}
		var data struct {
			Results []place `json:"results"`
		}
		if err := getWeatherJSON(ctx, GeocodeURL, q, &data); err != nil {
			return place{}, err
		}
		for _, p := range data.Results {
			if area != "" && !p.in(area) {
				continue
			}
			if !found || p.Population > best.Population {
				best, found = p, true
			}
			break // the service lists the best match first
		}
	}
	if !found {
		return place{}, errors.New("no such place found; use the official name of the town, " +
			"a two-letter country code, and regions written in full")
	}
	return best, nil
}

// getWeatherJSON tries twice, because the service now and then answers 503 for a
// moment.
func getWeatherJSON(ctx context.Context, base string, q url.Values, out any) error {
	retry, err := getWeatherOnce(ctx, base, q, out)
	if !retry {
		return err
	}
	select {
	case <-ctx.Done():
		return err
	case <-time.After(weatherRetryWait):
	}
	_, err = getWeatherOnce(ctx, base, q, out)
	return err
}

func getWeatherOnce(ctx context.Context, base string, q url.Values, out any) (retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?"+q.Encode(), nil)
	if err != nil {
		return false, errors.New("the weather service address is invalid")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("get_weather: %v", err)
		return true, errors.New("the weather service is not reachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("get_weather: service returned %d", resp.StatusCode)
		return resp.StatusCode >= 500, fmt.Errorf("the weather service returned an error (%d)", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
		log.Printf("get_weather: bad response: %v", err)
		return false, errors.New("the weather service sent an unreadable response")
	}
	return false, nil
}

// series can have gaps: null where a value is not forecast.
type series []*float64

func (s series) at(i int) *float64 {
	if i < 0 || i >= len(s) {
		return nil
	}
	return s[i]
}

// slice returns the known values from index a up to b.
func (s series) slice(a, b int) []float64 {
	var out []float64
	for i := a; i < b; i++ {
		if v := s.at(i); v != nil {
			out = append(out, *v)
		}
	}
	return out
}

// forecast is Open-Meteo's answer. Times are local to the place, without a zone.
type forecast struct {
	Current struct {
		Time      string   `json:"time"`
		Temp      *float64 `json:"temperature_2m"`
		FeelsLike *float64 `json:"apparent_temperature"`
		Humidity  *float64 `json:"relative_humidity_2m"`
		Code      *float64 `json:"weather_code"`
		Wind      *float64 `json:"wind_speed_10m"`
		WindFrom  *float64 `json:"wind_direction_10m"`
		Gusts     *float64 `json:"wind_gusts_10m"`
	} `json:"current"`
	Hourly struct {
		Time   []string `json:"time"`
		Temp   series   `json:"temperature_2m"`
		Rain   series   `json:"precipitation"`
		Chance series   `json:"precipitation_probability"`
		Code   series   `json:"weather_code"`
		Wind   series   `json:"wind_speed_10m"`
	} `json:"hourly"`
	Daily struct {
		Time    []string `json:"time"`
		Max     series   `json:"temperature_2m_max"`
		Min     series   `json:"temperature_2m_min"`
		Gusts   series   `json:"wind_gusts_10m_max"`
		UV      series   `json:"uv_index_max"`
		Sunrise []string `json:"sunrise"`
		Sunset  []string `json:"sunset"`
	} `json:"daily"`
}

const localTime = "2006-01-02T15:04"

var dayParts = []struct {
	name     string
	from, to int // hours
}{{"night 0-6h", 0, 6}, {"morning 6-12h", 6, 12}, {"afternoon 12-18h", 12, 18}, {"evening 18-24h", 18, 24}}

// format writes dates out with their weekday and marks today, because the model
// can't be trusted to work out which date "Saturday" is.
func (f *forecast) format(p place) (string, error) {
	now, err := time.Parse(localTime, f.Current.Time)
	if err != nil {
		return "", err
	}
	if len(f.Daily.Time) == 0 || len(f.Hourly.Time) == 0 {
		return "", errors.New("no forecast in the response")
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Weather for %s. Local time there: %s. Temperatures in °C, wind in km/h.\n\n",
		p, now.Format("Monday 2 January 2006, 15:04"))

	c := &f.Current
	parts := []string{describeCode(c.Code)}
	parts = appendValue(parts, "%.0f°", c.Temp)
	parts = appendValue(parts, "feels like %.0f°", c.FeelsLike)
	parts = appendValue(parts, "humidity %.0f%%", c.Humidity)
	if c.Wind != nil && c.WindFrom != nil {
		parts = append(parts, fmt.Sprintf("wind %.0f from the %s", *c.Wind, compass(*c.WindFrom)))
	}
	parts = appendValue(parts, "gusts %.0f", c.Gusts)
	sb.WriteString("Now: ")
	sb.WriteString(joinKnown(parts))
	sb.WriteString("\n\nNext hours:\n")

	thisHour := now.Format("2006-01-02T15") + ":00"
	listed := 0
	for i, t := range f.Hourly.Time {
		if t < thisHour || listed == forecastHours {
			continue
		}
		listed++
		sb.WriteString(t[len(t)-5:])
		sb.WriteString(": ")
		sb.WriteString(f.span(i, i+1))
		sb.WriteString("\n")
	}

	sb.WriteString("\nDays:\n")
	for d, date := range f.Daily.Time {
		day, err := time.Parse(time.DateOnly, date)
		if err != nil {
			return "", err
		}
		label := day.Format("Monday 2 January")
		switch date {
		case now.Format(time.DateOnly):
			label += " (today)"
		case now.AddDate(0, 0, 1).Format(time.DateOnly):
			label += " (tomorrow)"
		}
		var facts []string
		if lo, hi := f.Daily.Min.at(d), f.Daily.Max.at(d); lo != nil && hi != nil {
			facts = append(facts, degrees(*lo, *hi))
		}
		facts = appendValue(facts, "gusts up to %.0f", f.Daily.Gusts.at(d))
		facts = appendValue(facts, "UV index %.0f", f.Daily.UV.at(d))
		if d < len(f.Daily.Sunrise) && d < len(f.Daily.Sunset) {
			facts = append(facts, "sun "+clock(f.Daily.Sunrise[d])+" to "+clock(f.Daily.Sunset[d]))
		}
		sb.WriteString(label)
		sb.WriteString(": ")
		sb.WriteString(joinKnown(facts))
		sb.WriteString("\n")

		for _, part := range dayParts {
			// Looked up by time, since a day with a clock change may not have 24 hours.
			from, to := -1, -1
			for i, t := range f.Hourly.Time {
				if !strings.HasPrefix(t, date+"T") {
					continue
				}
				if h, err := strconv.Atoi(t[11:13]); err == nil && h >= part.from && h < part.to && t >= thisHour {
					if from < 0 {
						from = i
					}
					to = i + 1
				}
			}
			if from >= 0 { // else it is over
				sb.WriteString("- ")
				sb.WriteString(part.name)
				sb.WriteString(": ")
				sb.WriteString(f.span(from, to))
				sb.WriteString("\n")
			}
		}
	}
	return strings.TrimSpace(sb.String()), nil
}

// span describes the hours from index a up to b. Rain and the weather code are
// given for the hour before each time, so those are read one place further on.
func (f *forecast) span(a, b int) string {
	h := &f.Hourly
	var parts []string
	if codes := h.Code.slice(a+1, b+1); len(codes) > 0 {
		code := maxOf(codes)
		if code < 45 { // dry: the average cloud cover, not the cloudiest hour
			code = math.Round(sum(codes) / float64(len(codes)))
		}
		parts = append(parts, describeCode(&code))
	}
	if temps := h.Temp.slice(a, b); len(temps) > 0 {
		parts = append(parts, degrees(minOf(temps), maxOf(temps)))
	}
	if rain := h.Rain.slice(a+1, b+1); len(rain) > 0 {
		text := fmt.Sprintf("%.1f mm", sum(rain))
		if chance := h.Chance.slice(a+1, b+1); len(chance) > 0 {
			text += fmt.Sprintf(" (%.0f%% chance)", maxOf(chance))
		}
		parts = append(parts, text)
	}
	if wind := h.Wind.slice(a, b); len(wind) > 0 {
		parts = append(parts, fmt.Sprintf("wind %.0f", maxOf(wind)))
	}
	return joinKnown(parts)
}

func sum(v []float64) (total float64) {
	for _, x := range v {
		total += x
	}
	return total
}

func minOf(v []float64) float64 {
	m := v[0]
	for _, x := range v {
		m = min(m, x)
	}
	return m
}

func maxOf(v []float64) float64 {
	m := v[0]
	for _, x := range v {
		m = max(m, x)
	}
	return m
}

func appendValue(parts []string, format string, v *float64) []string {
	if v == nil {
		return parts
	}
	return append(parts, fmt.Sprintf(format, math.Round(*v)+0)) // adding 0 turns -0 into 0
}

func joinKnown(parts []string) string {
	if len(parts) == 0 {
		return "no data"
	}
	return strings.Join(parts, ", ")
}

func degrees(lo, hi float64) string {
	// As in appendValue, without -0.
	a, b := math.Round(lo)+0, math.Round(hi)+0
	if a == b {
		return fmt.Sprintf("%.0f°", a)
	}
	return fmt.Sprintf("%.0f° to %.0f°", a, b)
}

func clock(t string) string {
	_, c, _ := strings.Cut(t, "T")
	return c
}

func compass(deg float64) string {
	names := []string{"north", "northeast", "east", "southeast", "south", "southwest", "west", "northwest"}
	return names[(int(math.Round(deg/45))%8+8)%8]
}

var weatherCodes = map[int]string{
	0: "clear", 1: "mostly clear", 2: "partly cloudy", 3: "overcast",
	45: "fog", 48: "freezing fog",
	51: "light drizzle", 53: "drizzle", 55: "heavy drizzle", 56: "light freezing drizzle", 57: "freezing drizzle",
	61: "light rain", 63: "rain", 65: "heavy rain", 66: "light freezing rain", 67: "freezing rain",
	71: "light snow", 73: "snow", 75: "heavy snow", 77: "snow grains",
	80: "light showers", 81: "showers", 82: "heavy showers", 85: "light snow showers", 86: "heavy snow showers",
	95: "thunderstorm", 96: "thunderstorm with hail", 99: "thunderstorm with heavy hail",
}

func describeCode(code *float64) string {
	if code != nil {
		if s, ok := weatherCodes[int(*code)]; ok {
			return s
		}
	}
	return "unknown conditions"
}
