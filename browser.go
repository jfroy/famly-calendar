package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/chromedp/cdproto/network"
)

// Chrome's sanitized HAR omits standard credentials. Only consider successful
// child calendar reads, and retain the same allowlisted fields as login().
func calendarSession(r io.Reader) (session, error) {
	var archive struct {
		Log struct {
			Entries []struct {
				Request struct {
					Method, URL string
					Headers     []struct{ Name, Value string }
				}
				Response struct{ Status int }
			}
		}
	}
	if err := json.NewDecoder(io.LimitReader(r, 64<<20)).Decode(&archive); err != nil {
		return session{}, errors.New("cannot read HAR (limit 64 MiB). Clear Network and export just the calendar requests")
	}
	var chosen session
	for _, entry := range archive.Log.Entries {
		req := entry.Request
		if req.Method != "GET" || entry.Response.Status != 200 {
			continue
		}
		headers := network.Headers{}
		for _, h := range req.Headers {
			headers[strings.ToLower(h.Name)] = h.Value
		}
		candidate, ok := capture(req.URL, headers)
		if !ok {
			continue
		}
		if chosen.valid() && (candidate.Child != chosen.Child || candidate.Base != chosen.Base) {
			return session{}, errors.New("multiple calendars found. Clear Network and open only the desired child's calendar")
		}
		chosen = candidate
	}
	if !chosen.valid() {
		return session{}, errors.New("no usable Famly calendar request found. Check for a successful v2/calendar request with childId in Network")
	}
	return chosen, nil
}

func importCalendar(dir string) (session, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return session{}, err
	}
	if len(files) != 1 || !files[0].Type().IsRegular() || !strings.EqualFold(filepath.Ext(files[0].Name()), ".har") {
		return session{}, errors.New("expected exactly one .har file in the temporary folder")
	}
	f, err := os.Open(filepath.Join(dir, files[0].Name()))
	if err != nil {
		return session{}, err
	}
	defer f.Close()
	return calendarSession(f)
}

func defaultBrowserLogin(ctx context.Context) (s session, err error) {
	const site = "https://app.famly.co/"
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	dir, err := os.MkdirTemp("", "famly-calendar-")
	if err != nil {
		return session{}, err
	}
	defer func() {
		if cleanup := os.RemoveAll(dir); cleanup != nil {
			err = errors.Join(err, fmt.Errorf("remove the temporary calendar folder manually: %w", cleanup))
		}
	}()
	if err := exec.CommandContext(ctx, opener, site).Run(); err != nil {
		return session{}, fmt.Errorf("open %s in your usual browser", site)
	}
	fmt.Printf(`Sign in at %s with your usual password manager.
After signing in, open Chrome DevTools > Network. Clear the log.
Filter by /v2/calendar and open the desired child's Calendar in Famly.
Use Export HAR (sanitized) and save the .har in this temporary folder:
%s

On Mac, press Shift-Command-G in the Save dialog and enter the folder path.
Treat the file as a password. The folder and contents will be deleted on exit.
Press Return once the save completes.`, site, dir)
	ready := make(chan error, 1)
	go func() { _, err := bufio.NewReader(os.Stdin).ReadString('\n'); ready <- err }()
	select {
	case <-ctx.Done():
		return session{}, ctx.Err()
	case err := <-ready:
		if err != nil {
			return session{}, errors.New("login requires an interactive terminal")
		}
	}
	return importCalendar(dir)
}
