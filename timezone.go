package main

import (
	"strings"
	"time"
)

const wallTime = "20060102T150405"

// Describe the rolling feed window using the same IANA rules as the exporter.
// Include a year of padding on each side of the 28-day lookback and year ahead.
func writeTimezone(b *strings.Builder, now time.Time) {
	zone := now.Location()
	line(b, "X-WR-TIMEZONE:"+zone.String())
	if zone == time.UTC {
		return
	}
	line(b, "BEGIN:VTIMEZONE")
	line(b, "TZID:"+zone.String())
	start := time.Date(now.Year()-2, 1, 1, 0, 0, 0, 0, zone)
	end := start.AddDate(5, 0, 0)
	previous := start
	for t := start; t.Before(end); {
		kind := "STANDARD"
		if t.IsDST() {
			kind = "DAYLIGHT"
		}
		// RFC 5545 expresses the transition in local time before the change.
		_, offset := previous.Zone()
		before := t.In(time.FixedZone("", offset))
		name, _ := t.Zone()
		line(b, "BEGIN:"+kind)
		line(b, "DTSTART:"+before.Format(wallTime))
		line(b, "TZOFFSETFROM:"+before.Format("-0700"))
		line(b, "TZOFFSETTO:"+t.Format("-0700"))
		line(b, "TZNAME:"+escape.Replace(name))
		line(b, "END:"+kind)
		_, next := t.ZoneBounds()
		if next.IsZero() || !next.After(t) {
			break
		}
		previous, t = t, next
	}
	line(b, "END:VTIMEZONE")
}

func eventTime(field string, t time.Time, zone *time.Location) string {
	local := t.In(zone)
	// A repeated wall time denotes its first occurrence in iCalendar. Use UTC
	// for the second occurrence so a fall-back event never moves an hour.
	if start, _ := local.ZoneBounds(); !start.IsZero() {
		_, oldOffset := start.Add(-time.Second).Zone()
		_, offset := local.Zone()
		if local.Sub(start) < time.Duration(oldOffset-offset)*time.Second {
			return field + ":" + stamp(t)
		}
	}
	if zone == time.UTC {
		return field + ":" + stamp(t)
	}
	return field + ";TZID=" + zone.String() + ":" + local.Format(wallTime)
}
