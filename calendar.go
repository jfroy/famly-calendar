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

// The parent UI requests three weeks at a time. Align the first request
// with its week boundary and discard dates outside the requested window.
func (s session) read(ctx context.Context, client *http.Client, start time.Time, count int) ([]day, error) {
	if !s.valid() {
		return nil, errors.New("invalid Famly session")
	}
	var days []day
	first, last := start.Format(time.DateOnly), start.AddDate(0, 0, count).Format(time.DateOnly)
	offset, step := 0, 28
	if s.Parent {
		offset, step = -int(start.Weekday()), 21
	}
	for i := offset; i < count; i += step {
		q := url.Values{"day": {start.AddDate(0, 0, i).Format(time.DateOnly)}}
		if s.Parent {
			q.Set("type", "WEEK")
			q.Set("limit", "3")
			q.Set("plannedOnly", "true")
			q.Set("detailedInstitutionCalendar", "true")
		} else {
			q.Set("type", "RANGE")
			q.Set("childId", s.Child)
			q.Set("to", start.AddDate(0, 0, min(count, i+step)-1).Format(time.DateOnly))
		}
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
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("Famly HTTP %d (renew login for 401/403)", resp.StatusCode)
		}
		if err != nil || blocks == nil {
			return nil, errors.New("unexpected calendar response")
		}
		for _, block := range blocks {
			if block.Days == nil {
				return nil, errors.New("missing calendar days")
			}
			if !s.Parent {
				days = append(days, block.Days...)
				continue
			}
			for _, d := range block.Days {
				if _, err := time.Parse(time.DateOnly, d.Date); err != nil {
					return nil, errors.New("invalid calendar date")
				}
				if d.Date >= first && d.Date < last {
					days = append(days, d)
				}
			}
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

func calendar(days []day, now time.Time) ([]byte, int, error) {
	var b strings.Builder
	for _, v := range []string{"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Famly Calendar Exporter//EN", "X-WR-CALNAME:School"} {
		line(&b, v)
	}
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
			var start, end, occurrence string
			if closed || e.AllDay || e.Embed.AllDay || e.Embed.IsAllDay || e.From == "" || len(e.From) == 10 {
				start = "DTSTART;VALUE=DATE:" + date.Format("20060102")
				end = "DTEND;VALUE=DATE:" + date.AddDate(0, 0, 1).Format("20060102")
				occurrence = d.Date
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
				start = "DTSTART:" + stamp(from)
				if e.To != "" {
					to, err := parseTime(e.To, zone)
					if err != nil || to.Before(from) {
						return nil, 0, errors.New("invalid event end")
					}
					if to.After(from) {
						end = "DTEND:" + stamp(to)
					}
				}
			}
			// Preserve the original exporter's UID format across upgrades.
			var id any
			raw := first(string(e.Originator.ID), string(e.Embed.EventID), string(e.EventID))
			if raw == "" || raw == `""` {
				id = []string{title, start}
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
