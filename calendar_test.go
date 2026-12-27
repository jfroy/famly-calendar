package main

import (
	"encoding/json"
	"fmt"
	"github.com/chromedp/cdproto/network"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sample(t *testing.T) session {
	t.Helper()
	h := network.Headers{"Cookie": "private", "X-Famly-Accesstoken": "example"}
	s, ok := capture("https://app.famly.co/api/v2/calendar?childId=abc", h)
	if !ok || len(s.Headers) != 1 {
		t.Fatal("incorrect headers")
	}
	for _, host := range []string{"https://app.famly.co.example", "http://app.famly.co"} {
		if _, ok := capture(host+"/api/v2/calendar?childId=abc", h); ok {
			t.Fatal("untrusted origin")
		}
	}
	return s
}

func local(t *testing.T) time.Time {
	z, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	return time.Date(2026, 3, 7, 0, 0, 0, 0, z)
}

const fixture = `[{"days":[{"day_localdate":"2026-03-08","events":[
 {"originator":{"type":"Famly.Daycare:Event","id":"private"},"title":"Field trip, A;B\nC","from":"2026-03-08T09:00:00","to":"2026-03-08T17:00:00Z"},
 {"originator":{"type":"Famly.Daycare:ChildNote"},"title":"private"},
 {"originator":{"type":"Famly.Daycare:ClosingDay","id":2},"title":"Closed"}
]}]}]`

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestRangesAndCalendar(t *testing.T) {
	s := sample(t)
	dates := []string{"2026-03-07/2026-04-03", "2026-04-04/2026-04-04"}
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		if q.Get("day")+"/"+q.Get("to") != dates[0] || q.Get("childId") != "abc" || r.Header.Get("X-Famly-Accesstoken") != "example" {
			t.Fatal("invalid calendar request")
		}
		dates = dates[1:]
		return response(200, fixture), nil
	})}
	now := local(t)
	days, err := s.read(t.Context(), client, now, 29)
	if err != nil || len(dates) != 0 {
		t.Fatal("fetch", err)
	}
	body, count, err := calendar(days, now)
	if err != nil || count != 2 || strings.Contains(string(body), "private") {
		t.Fatal("filter", count, err)
	}
	for _, field := range []string{"DTSTART;TZID=America/Los_Angeles:20260308T090000", "DTEND;TZID=America/Los_Angeles:20260308T100000", "DTSTART;VALUE=DATE:20260308", "DTEND;VALUE=DATE:20260309", `SUMMARY:Field trip\, A\;B\nC`} {
		if !strings.Contains(string(body), field+"\r\n") {
			t.Error(field)
		}
	}
}

func TestFolding(t *testing.T) {
	var b strings.Builder
	value := "SUMMARY:" + strings.Repeat("🎒", 80)
	line(&b, value)
	if strings.ReplaceAll(b.String(), "\r\n ", "") != value+"\r\n" {
		t.Fatal("broken fold")
	}
	for _, s := range strings.Split(b.String(), "\r\n") {
		if len(s) > 75 {
			t.Fatal("too long")
		}
	}
}

func TestFeed(t *testing.T) {
	dir := t.TempDir()
	key, err := feedKey(dir)
	if err != nil || len(key) != 64 {
		t.Fatal(err)
	}
	if other, _ := feedKey(dir); other != key {
		t.Fatal("key changed")
	}
	a := &app{sessionPath: filepath.Join(dir, "session.json"), cache: filepath.Join(dir, "school.ics"), zone: time.UTC}
	h := a.handler(key)
	path := "/" + key + ".ics"
	check := func(url string, status int, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
		if w.Code != status || !strings.Contains(w.Body.String(), want) {
			t.Errorf("expected %d, got %d", status, w.Code)
		}
	}
	check("/healthz", 200, "")
	check("/readyz", 503, "")
	check("/metrics", 200, "famly_calendar_last_success_timestamp_seconds 0\n")
	check(path, 503, "")
	check("/", 404, "")
	data, _ := json.Marshal(sample(t))
	if err := save(a.sessionPath, data); err != nil {
		t.Fatal(err)
	}
	old := client
	t.Cleanup(func() { client = old })
	status := 200
	client = &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) { return response(status, fixture), nil })}
	if err := a.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("/readyz", 200, "")
	check(path, 200, "Field trip")
	check(path+"?x", 404, "")
	status = 401
	if err := a.refresh(t.Context()); err == nil || !strings.Contains(fmt.Sprint(err), "401") {
		t.Fatal(err)
	}
	check(path, 200, "Field trip")
	check("/metrics", 200, "famly_calendar_credentials_rejected 1\n")
	lastGood := a.metrics.lastSuccess
	if lastGood == 0 {
		t.Fatal("lost successful export time")
	}
	status = 403
	if err := a.refresh(t.Context()); err == nil {
		t.Fatal("expected 403")
	}
	check("/metrics", 200, "famly_calendar_credentials_rejected 1\n")
	status = 503
	if err := a.refresh(t.Context()); err == nil {
		t.Fatal("expected upstream failure")
	}
	check("/metrics", 200, "famly_calendar_credentials_rejected 0\n")
	check("/metrics", 200, "famly_calendar_export_failures_total 3\n")
	check("/metrics", 200, fmt.Sprintf("famly_calendar_last_success_timestamp_seconds %d\n", lastGood))
	oldTime := time.Now().Add(-9 * time.Hour)
	if err := os.Chtimes(a.cache, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	restarted := &app{cache: a.cache}
	restarted.loadCache()
	if restarted.body.Load() == nil || restarted.metrics.lastSuccess != oldTime.Unix() {
		t.Fatal("restart reset cache freshness")
	}
	status = 200
	if err := a.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("/metrics", 200, "famly_calendar_credentials_rejected 0\n")
	info, err := os.Stat(a.cache)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("cache permissions")
	}
}

func TestCalendarZone(t *testing.T) {
	now := local(t)
	b, _, err := calendar(nil, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		"X-WR-TIMEZONE:America/Los_Angeles",
		"BEGIN:VTIMEZONE\r\nTZID:America/Los_Angeles",
		"BEGIN:DAYLIGHT\r\nDTSTART:20260308T020000\r\nTZOFFSETFROM:-0800\r\nTZOFFSETTO:-0700",
		"BEGIN:STANDARD\r\nDTSTART:20261101T020000\r\nTZOFFSETFROM:-0700\r\nTZOFFSETTO:-0800",
	} {
		if !strings.Contains(string(b), s+"\r\n") {
			t.Errorf("missing %q", s)
		}
	}
	for input, want := range map[string]string{
		"2026-01-05T17:00:00Z": "DTSTART;TZID=America/Los_Angeles:20260105T090000",
		"2026-07-05T16:00:00Z": "DTSTART;TZID=America/Los_Angeles:20260705T090000",
		"2026-11-01T08:30:00Z": "DTSTART;TZID=America/Los_Angeles:20261101T013000",
		"2026-11-01T09:30:00Z": "DTSTART:20261101T093000Z",
	} {
		instant, err := time.Parse(time.RFC3339, input)
		if err != nil {
			t.Fatal(err)
		}
		if got := eventTime("DTSTART", instant, now.Location()); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestStableFallbackUID(t *testing.T) {
	var e event
	e.Originator.Type = "Famly.Daycare:Event"
	e.Title = "Trip"
	e.From = "2026-03-08T16:00:00Z"
	days := []day{{Date: "2026-03-08", Events: []event{e}}}
	var previous string
	for _, now := range []time.Time{local(t).UTC(), local(t)} {
		b, _, err := calendar(days, now)
		if err != nil {
			t.Fatal(err)
		}
		_, rest, ok := strings.Cut(string(b), "UID:")
		uid, _, _ := strings.Cut(rest, "\r\nDTSTAMP:")
		if !ok || previous != "" && uid != previous {
			t.Fatal("UID changed with display timezone")
		}
		previous = uid
	}
}

func TestWholeDayIntervals(t *testing.T) {
	for _, tc := range []struct{ date, from, to, start, end string }{
		{"2027-01-27", "2027-01-27T08:00:00+00:00", "2027-01-28T07:59:59+00:00", "20270127", "20270128"},
		{"2026-03-08", "2026-03-08T08:00:00Z", "2026-03-09T06:59:59Z", "20260308", "20260309"},
		{"2026-11-01", "2026-11-01T07:00:00Z", "2026-11-02T07:59:59Z", "20261101", "20261102"},
		{"2026-12-31", "2026-12-31T00:00:00", "2027-01-01T23:59:59", "20261231", "20270102"},
	} {
		t.Run(tc.date, func(t *testing.T) {
			var e event
			e.Originator.Type = "Famly.Daycare:Event"
			e.Embed.Timezone = "America/Los_Angeles"
			e.From, e.To = tc.from, tc.to
			render := func() string {
				b, count, err := calendar([]day{{Date: tc.date, Events: []event{e}}}, local(t).UTC())
				if err != nil || count != 1 {
					t.Fatal(count, err)
				}
				return string(b)
			}
			body := render()
			if !strings.Contains(body, "DTSTART;VALUE=DATE:"+tc.start+"\r\nDTEND;VALUE=DATE:"+tc.end+"\r\n") {
				t.Error("wrong date range")
			}
			_, uid, _ := strings.Cut(body, "UID:")
			uid, _, _ = strings.Cut(uid, "\r\nDTSTAMP:")
			e.To = strings.Replace(e.To, ":59:59", ":59:58", 1)
			near := render()
			if strings.Contains(near, "VALUE=DATE") || !strings.Contains(near, "UID:"+uid+"\r\n") {
				t.Fatal("partial day or UID regression")
			}
		})
	}
}
