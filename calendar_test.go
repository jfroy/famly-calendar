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
	for _, field := range []string{"DTSTART:20260308T160000Z", "DTEND:20260308T170000Z", "DTSTART;VALUE=DATE:20260308", "DTEND;VALUE=DATE:20260309", `SUMMARY:Field trip\, A\;B\nC`} {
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
	info, err := os.Stat(a.cache)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("cache permissions")
	}
}

func TestParentCalendar(t *testing.T) {
	const base = "https://app.famly.co/famlyapi/v2/calendar"
	const query = "?type=WEEK&limit=3&plannedOnly=true&day=2026-03-01&detailedInstitutionCalendar=true"
	h := network.Headers{"X-Famly-Accesstoken": "test"}
	s, ok := capture(base+query, h)
	if !ok || !s.Parent || s.Child != "" {
		t.Fatal("missed parent calendar")
	}
	for _, suffix := range []string{"", query + "&employeeId=abc", query + "&institutionId=abc", query + "&childId=null", "?plannedOnly=false"} {
		if _, ok := capture(base+suffix, h); ok {
			t.Error("accepted unrelated request", suffix)
		}
	}
	if _, ok := capture(base+query, nil); ok {
		t.Fatal("missing session header")
	}
	dates := []string{"2026-03-01", "2026-03-22"}
	c := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		if len(dates) == 0 || q.Get("day") != dates[0] || q.Has("childId") || q.Get("plannedOnly") != "true" || q.Get("detailedInstitutionCalendar") != "true" || q.Get("type") != "WEEK" || q.Get("limit") != "3" {
			t.Fatal("unexpected parent query")
		}
		dates = dates[1:]
		return response(200, strings.Replace(fixture, "2026-03-08", q.Get("day"), 1)), nil
	})}
	days, err := s.read(t.Context(), c, local(t), 22)
	if err != nil || len(dates) != 0 || len(days) != 1 || days[0].Date != "2026-03-22" {
		t.Fatal("bad parent window", err)
	}
}
