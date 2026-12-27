package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	_ "time/tzdata"
)

type day struct {
	Date   string `json:"day_localdate"`
	Events []event
}
type event struct {
	Originator struct {
		Type string
		ID   json.RawMessage
	}
	Title, From, To string
	EventID         json.RawMessage
	AllDay          bool
	Embed           struct {
		Title, Name, Timezone string
		EventID               json.RawMessage
		AllDay, IsAllDay      bool
	}
}

// Read consecutive inclusive ranges using calendar dates even across DST.
func (s session) read(ctx context.Context, client *http.Client, start time.Time, count int) ([]day, error) {
	if !s.valid() {
		return nil, errors.New("invalid Famly session")
	}
	var days []day
	for i := 0; i < count; i += 28 {
		q := url.Values{"type": {"RANGE"}, "childId": {s.Child}, "day": {start.AddDate(0, 0, i).Format(time.DateOnly)}, "to": {start.AddDate(0, 0, min(count, i+28)-1).Format(time.DateOnly)}}
		req, err := http.NewRequestWithContext(ctx, "GET", s.Base+"/v2/calendar?"+q.Encode(), nil)
		if err != nil {
			return nil, errors.New("invalid calendar URL")
		}
		for k, v := range s.Headers {
			req.Header.Set(k, v)
		}
		req.Header.Set("Content-Type", "application/json")
		id := make([]byte, 16)
		rand.Read(id)
		id[6] = id[6]&15 | 64
		id[8] = id[8]&63 | 128
		req.Header.Set("X-Famly-Request-Uuid", fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]))
		resp, err := client.Do(req)
		if err != nil {
			return nil, errors.New("calendar request failed")
		}
		var blocks []struct{ Days []day }
		err = json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&blocks)
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("Famly HTTP %d: %w", resp.StatusCode, errRejected)
		}
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("Famly HTTP %d", resp.StatusCode)
		}
		if err != nil || blocks == nil {
			return nil, errors.New("unexpected calendar response")
		}
		for _, block := range blocks {
			if block.Days == nil {
				return nil, errors.New("missing calendar days")
			}
			days = append(days, block.Days...)
		}
	}
	return days, nil
}

func stamp(t time.Time) string { return t.UTC().Format("20060102T150405Z") }
func parseTime(s string, zone *time.Location) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, zone); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("invalid event time")
}

func line(b *strings.Builder, value string) {
	n := 0
	for _, r := range value {
		if r < 32 || r == 127 {
			r = ' '
		}
		size := len(string(r))
		if n+size > 75 {
			b.WriteString("\r\n ")
			n = 1
		}
		b.WriteRune(r)
		n += size
	}
	b.WriteString("\r\n")
}

var escape = strings.NewReplacer("\\", "\\\\", "\r\n", "\\n", "\n", "\\n", "\r", "\\n", ",", "\\,", ";", "\\;")

func first(values ...string) string {
	for _, s := range values {
		if s != "" && s != "null" {
			return s
		}
	}
	return ""
}

func dateFields(start, exclusiveEnd time.Time) (string, string) {
	return "DTSTART;VALUE=DATE:" + start.Format("20060102"), "DTEND;VALUE=DATE:" + exclusiveEnd.Format("20060102")
}

// Famly also represents whole days as midnight through the last local
// second. Compare wall times because a day can be 23 or 25 hours long.
func wholeDays(from, to time.Time, zone *time.Location) bool {
	a, b := from.In(zone), to.In(zone)
	return a.Hour() == 0 && a.Minute() == 0 && a.Second() == 0 && a.Nanosecond() == 0 &&
		b.Hour() == 23 && b.Minute() == 59 && b.Second() == 59
}

func calendar(days []day, now time.Time) ([]byte, int, error) {
	var b strings.Builder
	for _, v := range []string{"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Famly Calendar Exporter//EN", "X-WR-CALNAME:School"} {
		line(&b, v)
	}
	writeTimezone(&b, now)
	seen := map[string]bool{}
	for _, d := range days {
		date, err := time.Parse(time.DateOnly, d.Date)
		if err != nil || d.Events == nil {
			return nil, 0, errors.New("invalid calendar day")
		}
		for _, e := range d.Events {
			kind := e.Originator.Type
			closed := kind == "Famly.Daycare:ClosingDay"
			if !closed && kind != "Famly.Daycare:Event" {
				continue
			}
			fallback := "School event"
			if closed {
				fallback = "School closed"
			}
			title := first(e.Title, e.Embed.Title, e.Embed.Name, fallback)
			var start, end, occurrence, uidStart string
			if closed || e.AllDay || e.Embed.AllDay || e.Embed.IsAllDay || e.From == "" || len(e.From) == 10 {
				start, end = dateFields(date, date.AddDate(0, 0, 1))
				occurrence = d.Date
				uidStart = start
			} else {
				zone := now.Location()
				if e.Embed.Timezone != "" {
					zone, err = time.LoadLocation(e.Embed.Timezone)
					if err != nil {
						return nil, 0, errors.New("invalid event timezone")
					}
				}
				from, err := parseTime(e.From, zone)
				if err != nil {
					return nil, 0, err
				}
				uidStart = "DTSTART:" + stamp(from)
				start = eventTime("DTSTART", from, now.Location())
				if e.To != "" {
					to, err := parseTime(e.To, zone)
					if err != nil || to.Before(from) {
						return nil, 0, errors.New("invalid event end")
					}
					if wholeDays(from, to, zone) {
						// Retain the timed UID even when we change the display to all-day.
						start, end = dateFields(from.In(zone), to.In(zone).AddDate(0, 0, 1))
					} else if to.After(from) {
						end = eventTime("DTEND", to, now.Location())
					}
				}
			}
			// Preserve the original exporter's UID format across upgrades.
			var id any
			raw := first(string(e.Originator.ID), string(e.Embed.EventID), string(e.EventID))
			if raw == "" || raw == `""` {
				id = []string{title, uidStart}
			} else {
				id = json.RawMessage(raw)
			}
			var dayKey any
			if occurrence != "" {
				dayKey = occurrence
			}
			key, _ := json.Marshal([]any{kind, id, dayKey})
			uid := fmt.Sprintf("%x@famly-calendar", sha256.Sum256(key))
			if seen[uid] {
				continue
			}
			seen[uid] = true
			for _, v := range []string{"BEGIN:VEVENT", "UID:" + uid, "DTSTAMP:" + stamp(now), start, end, "SUMMARY:" + escape.Replace(title), "END:VEVENT"} {
				if v != "" {
					line(&b, v)
				}
			}
		}
	}
	line(&b, "END:VCALENDAR")
	return []byte(b.String()), len(seen), nil
}
