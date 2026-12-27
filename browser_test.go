package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const calendarEntry = `{"request":{"method":"GET","url":"https://famlyapi.famly.co/v2/calendar?childId=one","headers":[{"name":"X-Famly-Accesstoken","value":"test-only"},{"name":"Cookie","value":"ignore"}]},"response":{"status":200}}`

func TestCalendarSession(t *testing.T) {
	for _, tc := range []struct {
		name, entries string
		ok            bool
	}{
		{"single", calendarEntry, true},
		{"repeated", calendarEntry + "," + calendarEntry, true},
		{"multiple children", calendarEntry + "," + strings.Replace(calendarEntry, "=one", "=two", 1), false},
		{"wrong host", strings.Replace(calendarEntry, "famly.co", "famly.co.example", 1), false},
		{"unauthorized", strings.Replace(calendarEntry, "200", "401", 1), false},
		{"different endpoint", strings.Replace(calendarEntry, "/calendar", "/messages", 1), false},
		{"missing token", strings.Replace(calendarEntry, "X-Famly-Accesstoken", "other", 1), false},
		{"invalid", "test-only", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := calendarSession(strings.NewReader(`{"log":{"entries":[` + tc.entries + `]}}`))
			if (err == nil) != tc.ok {
				t.Fatalf("unexpected result: %v", err)
			}
			if err != nil && strings.Contains(err.Error(), "test-only") {
				t.Fatal("leaked session data")
			}
			if tc.ok && (s.Child != "one" || len(s.Headers) != 1 || s.Headers["x-famly-accesstoken"] != "test-only") {
				t.Fatal("wrong session")
			}
		})
	}
}

func TestDefaultBrowserLogin(t *testing.T) {
	// Simulate a desktop opener, a Chrome export, and Return in the terminal.
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	for _, name := range []string{"open", "xdg-open"} {
		script := `#!/bin/sh
test "$1" = "https://app.famly.co/" || exit 1
for dir in "$TMPDIR"/famly-calendar-*; do
 printf '%s' '{"log":{"entries":[` + calendarEntry + `]}}' > "$dir/Chrome.har"
done
`
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old }()
	w.WriteString("\n")
	w.Close()
	s, err := defaultBrowserLogin(t.Context())
	if err != nil || s.Child != "one" {
		t.Fatal(err)
	}
	files, err := os.ReadDir(tmp)
	if err != nil || len(files) != 0 {
		t.Fatal("temporary file left behind")
	}
}
