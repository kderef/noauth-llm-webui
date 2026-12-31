package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeWeather stands in for Open-Meteo: places per language, and two days of
// weather in which it only rains (2 mm) between 14:00 and 15:00 tomorrow.
func fakeWeather(t *testing.T, places map[string]string) *[]string {
	t.Helper()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path == "/geo" {
			asked = append(asked, q.Get("name")+"/"+q.Get("countryCode"))
			fmt.Fprintf(w, `{"results":[%s]}`, places[q.Get("language")])
			return
		}
		asked = append(asked, q.Get("latitude"))
		var times, temps, rain, codes, chance []string
		for i := range 48 {
			times = append(times, fmt.Sprintf(`"2026-12-%02dT%02d:00"`, 30+i/24, i%24))
			temps = append(temps, fmt.Sprint(i%24-5))
			mm, code := "0", "0"
			if i == 24+15 { // the hour before 15:00
				mm, code = "2", "61"
			}
			rain, codes, chance = append(rain, mm), append(codes, code), append(chance, "null")
		}
		list := func(v []string) string { return "[" + strings.Join(v, ",") + "]" }
		fmt.Fprintf(w, `{"current":{"time":"2026-12-30T15:45","temperature_2m":-0.2,"weather_code":3,"wind_speed_10m":10,"wind_direction_10m":350},
			"hourly":{"time":%s,"temperature_2m":%s,"precipitation":%s,"weather_code":%s,"precipitation_probability":%s},
			"daily":{"time":["2026-12-30","2026-12-31"],"temperature_2m_max":[18,18],"temperature_2m_min":[-5,-5],
			"sunrise":["2026-12-30T08:48","2026-12-31T08:48"],"sunset":["2026-12-30T16:35","2026-12-31T16:36"]}}`,
			list(times), list(temps), list(rain), list(codes), list(chance))
	}))
	t.Cleanup(srv.Close)
	oldGeo, oldForecast := geocodeURL, forecastURL
	geocodeURL, forecastURL = srv.URL+"/geo", srv.URL+"/forecast"
	t.Cleanup(func() { geocodeURL, forecastURL = oldGeo, oldForecast })
	return &asked
}

const (
	hagueZA = `{"name":"Den Haag","country_code":"ZA","country":"South Africa","admin1":"Eastern Cape","latitude":-31}`
	hagueNL = `{"name":"Den Haag","country_code":"NL","country":"Nederland","admin1":"Zuid-Holland","latitude":52,"population":474292}`
)

func TestWeatherFindsPlace(t *testing.T) {
	asked := fakeWeather(t, map[string]string{"en": hagueZA, "nl": hagueNL + "," + hagueZA})
	for in, want := range map[string]string{
		"Den Haag":               "Den Haag, Zuid-Holland, Nederland",
		"Den Haag, NL":           "Den Haag, Zuid-Holland, Nederland",
		"Den Haag, Eastern Cape": "Den Haag, Eastern Cape, South Africa",
	} {
		if got, _, err := weather(t.Context(), in, ""); err != nil || !strings.HasPrefix(got, "Weather for "+want+". ") {
			t.Errorf("%q = %.80q, %v", in, got, err)
		}
	}
	if _, _, err := weather(t.Context(), "Den Haag, Texas", ""); err == nil {
		t.Error("a place in the wrong region was accepted")
	}

	*asked = nil
	weather(t.Context(), "Den Haag", "nl")
	if got := strings.Join(*asked, " "); got != "Den Haag/NL Den Haag/NL 52" {
		t.Errorf("asked for %s", got)
	}
}

func TestWeatherHome(t *testing.T) {
	asked := fakeWeather(t, map[string]string{"nl": hagueNL})
	t.Setenv("WEATHER_HOME", "")
	if _, _, err := weather(t.Context(), "", ""); err == nil || len(*asked) != 0 {
		t.Errorf("without a home: %v, asked %v", err, *asked)
	}
	t.Setenv("WEATHER_HOME", "Den Haag, NL")
	if got, _, err := weather(t.Context(), "", ""); err != nil || !strings.Contains(got, "where they live.\nWeather for Den Haag, Zuid-Holland") {
		t.Errorf("home = %.80q, %v", got, err)
	}
}

func TestWeatherText(t *testing.T) {
	fakeWeather(t, map[string]string{"nl": hagueNL})
	got, sources, err := weather(t.Context(), "Den Haag", "")
	if err != nil || len(sources) != 1 {
		t.Fatal(err, sources)
	}
	for _, want := range []string{
		"Local time there: Wednesday 30 December 2026, 15:45",
		"Now: overcast, 0°, wind 10 from the north\n",
		"Next hours:\n15:00: clear, 10°, 0.0 mm\n",
		"Wednesday 30 December (today): -5° to 18°, sun 08:48 to 16:35\n- afternoon 12-18h: clear, 10° to 12°, 0.0 mm\n",
		"Thursday 31 December (tomorrow): ",
		"- morning 6-12h: clear, 1° to 6°, 0.0 mm\n- afternoon 12-18h: light rain, 7° to 12°, 2.0 mm\n- evening 18-24h: clear",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestWeatherRetries(t *testing.T) {
	oldURL, oldWait := geocodeURL, weatherRetryWait
	t.Cleanup(func() { geocodeURL, weatherRetryWait = oldURL, oldWait })
	weatherRetryWait = 0
	for status, want := range map[int]int{503: 2, 400: 1} {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.WriteHeader(status)
		}))
		geocodeURL = srv.URL
		_, _, err := weather(t.Context(), "Den Haag", "")
		srv.Close()
		if err == nil || calls != want {
			t.Errorf("status %d: %d calls, err %v", status, calls, err)
		}
	}
}

func TestWeatherInChat(t *testing.T) {
	fakeWeather(t, map[string]string{"nl": hagueNL})
	call := strings.NewReplacer("web_search", weatherToolName, `{\"que`, `{\"place\":\"Den Haag\"}`).Replace(silentCallSSE)
	up, seen := scriptedUpstream(t, call, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(`,"web_search":true`))
	if !strings.Contains(out, "open-meteo.com") || !strings.Contains(out, "event: done") {
		t.Errorf("events:\n%s", out)
	}
	if p := seen(); len(p) != 2 || !strings.Contains(fmt.Sprint(p[1]["messages"]), "Zuid-Holland") {
		t.Errorf("upstream calls = %v", p)
	}
}
