package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

type session struct {
	Base    string            `json:"base"`
	Child   string            `json:"child,omitempty"`
	Parent  bool              `json:"parent,omitempty"`
	Headers map[string]string `json:"headers"`
}

func trusted(base string) bool {
	switch base {
	case "https://app.famly.co/famlyapi", "https://app.famly.de/famlyapi",
		"https://app.famly.co/api", "https://app.famly.de/api", "https://famlyapi.famly.co", "https://famlyapi.famly.de":
		return true
	}
	return false
}

func capture(raw string, headers network.Headers) (session, bool) {
	u, err := url.Parse(raw)
	if err != nil || !strings.HasSuffix(u.Path, "/v2/calendar") {
		return session{}, false
	}
	q := u.Query()
	if u.User != nil || q.Get("institutionId") != "" || q.Get("employeeId") != "" {
		return session{}, false
	}
	s := session{
		Base:    u.Scheme + "://" + u.Host + strings.TrimSuffix(u.Path, "/v2/calendar"),
		Child:   q.Get("childId"),
		Parent:  !q.Has("childId") && q.Get("plannedOnly") == "true",
		Headers: map[string]string{},
	}
	for k, v := range headers {
		switch k = strings.ToLower(k); k {
		case "x-famly-accesstoken", "x-famly-version", "x-famly-platform", "x-famly-installationid":
			if value, ok := v.(string); ok {
				s.Headers[k] = value
			}
		}
	}
	return s, s.valid()
}
func (s session) valid() bool {
	if !trusted(s.Base) || s.Headers["x-famly-accesstoken"] == "" {
		return false
	}
	if s.Parent {
		return s.Child == ""
	}
	return s.Child != "" && s.Child != "undefined" && s.Child != "null"
}

func login(ctx context.Context) (session, error) {
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.Flag("headless", false))
	if path := os.Getenv("CHROME"); path != "" {
		opts = append(opts, chromedp.ExecPath(path))
	}
	alloc, stop := chromedp.NewExecAllocator(ctx, opts...)
	defer stop()
	browser, closeBrowser := chromedp.NewContext(alloc, chromedp.WithErrorf(func(string, ...any) {}))
	defer closeBrowser()
	browser, cancel := context.WithTimeout(browser, 10*time.Minute)
	defer cancel()
	found := make(chan session, 1)
	rejected := make(chan string, 1)
	err := chromedp.Listen(browser, func(ev any) {
		r, ok := ev.(*network.EventRequestWillBeSent)
		if !ok || r.Request.Method != "GET" {
			return
		}
		u, err := url.Parse(r.Request.URL)
		if err != nil || !strings.HasSuffix(u.Path, "/v2/calendar") {
			return
		}
		if s, ok := capture(r.Request.URL, r.Request.Headers); ok {
			select {
			case found <- s:
			default:
			}
		} else {
			q := u.Query()
			msg := fmt.Sprintf("Ignored calendar request (known API=%t, child=%t, planned=%t, staff/site=%t, session header=%t). Open My Calendar.", trusted(s.Base), q.Has("childId"), q.Get("plannedOnly") == "true", q.Has("institutionId") || q.Has("employeeId"), s.Headers["x-famly-accesstoken"] != "")
			select {
			case rejected <- msg:
			default:
			}
		}
	})
	fmt.Println("Sign in and open My Calendar or a child's calendar within ten minutes.")
	if err == nil {
		_, err = chromedp.Run(browser, chromedp.Navigate("https://app.famly.co/"))
	}
	if err != nil {
		return session{}, errors.New("could not open Famly in Chrome, check CHROME and desktop access")
	}
	for {
		select {
		case msg := <-rejected:
			fmt.Println(msg)
		case s := <-found:
			if s.Parent {
				fmt.Println("Detected parent calendar. Verifying access...")
			} else {
				fmt.Println("Detected child calendar. Verifying access...")
			}
			return s, nil
		case <-browser.Done():
			return session{}, errors.New("no supported Famly calendar detected")
		}
	}
}
