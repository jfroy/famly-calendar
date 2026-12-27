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
	Child   string            `json:"child"`
	Headers map[string]string `json:"headers"`
}

func trusted(base string) bool {
	switch base {
	case "https://app.famly.co/api", "https://app.famly.de/api", "https://famlyapi.famly.co", "https://famlyapi.famly.de":
		return true
	}
	return false
}

func capture(raw string, headers network.Headers) (session, bool) {
	u, err := url.Parse(raw)
	if err != nil || !strings.HasSuffix(u.Path, "/v2/calendar") {
		return session{}, false
	}
	s := session{u.Scheme + "://" + u.Host + strings.TrimSuffix(u.Path, "/v2/calendar"), u.Query().Get("childId"), map[string]string{}}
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
	return trusted(s.Base) && s.Child != "" && s.Child != "undefined" && s.Child != "null" && s.Headers["x-famly-accesstoken"] != ""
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
	err := chromedp.Listen(browser, func(ev any) {
		r, ok := ev.(*network.EventRequestWillBeSent)
		if !ok || r.Request.Method != "GET" {
			return
		}
		if s, ok := capture(r.Request.URL, r.Request.Headers); ok {
			select {
			case found <- s:
			default:
			}
		}
	})
	fmt.Println("Sign in and open the desired child's calendar within ten minutes.")
	if err == nil {
		_, err = chromedp.Run(browser, chromedp.Navigate("https://app.famly.co/"))
	}
	if err != nil {
		return session{}, errors.New("could not open Famly in Chrome, check CHROME and desktop access")
	}
	select {
	case s := <-found:
		return s, nil
	case <-browser.Done():
		return session{}, errors.New("no child calendar detected")
	}
}
