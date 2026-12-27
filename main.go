package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

var version = "dev"
var client = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func save(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

type app struct {
	sessionPath, cache string
	zone               *time.Location
	body               atomic.Pointer[[]byte]
}

func (a *app) refresh(ctx context.Context) error {
	data, err := os.ReadFile(a.sessionPath)
	if err != nil {
		return err
	}
	var s session
	if json.Unmarshal(data, &s) != nil {
		return errors.New("invalid session file")
	}
	now := time.Now().In(a.zone)
	days, err := s.read(ctx, client, now.AddDate(0, 0, -28), 394)
	if err != nil {
		return err
	}
	body, count, err := calendar(days, now)
	if err != nil {
		return err
	}
	if count == 0 && os.Getenv("ALLOW_EMPTY") != "1" {
		return errors.New("empty export refused, check calendar or set ALLOW_EMPTY=1")
	}
	if err = save(a.cache, body); err != nil {
		return err
	}
	a.body.Store(&body)
	log.Printf("saved %d school events", count)
	return nil
}

func (a *app) handler(key string) http.Handler {
	path := "/" + key + ".ics"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if r.Method != "GET" && r.Method != "HEAD" {
			w.WriteHeader(404)
			return
		}
		body := a.body.Load()
		switch r.URL.Path {
		case "/healthz":
			w.WriteHeader(200)
			return
		case "/readyz":
			if body == nil {
				w.WriteHeader(503)
			} else {
				w.WriteHeader(200)
			}
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.RequestURI), []byte(path)) != 1 {
			w.WriteHeader(404)
			return
		}
		if body == nil {
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		w.Write(*body)
	})
}

func feedKey(dir string) (string, error) {
	path := filepath.Join(dir, "feed-key")
	key := os.Getenv("FEED_KEY")
	if key == "" {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			b := make([]byte, 32)
			rand.Read(b)
			key = hex.EncodeToString(b)
			return key, save(path, []byte(key+"\n"))
		}
		if err != nil {
			return "", err
		}
		key = strings.TrimSpace(string(data))
	}
	if _, err := hex.DecodeString(key); err != nil || len(key) != 64 {
		return "", errors.New("feed key must be 64 hex characters")
	}
	return key, nil
}

func (a *app) serve(ctx context.Context, dir string) error {
	key, err := feedKey(dir)
	if err != nil {
		return err
	}
	if data, err := os.ReadFile(a.cache); err == nil && len(data) > 0 {
		a.body.Store(&data)
	}
	addr := env("HTTP_ADDR", "127.0.0.1:"+env("PORT", "8787"))
	srv := &http.Server{Addr: addr, Handler: a.handler(key), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: time.Minute}
	go func() {
		for {
			if err := a.refresh(ctx); err != nil {
				log.Printf("refresh failed: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(6 * time.Hour):
			}
		}
	}()
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	log.Printf("famly-calendar %s listening on %s", version, addr)
	err = srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func run(ctx context.Context) error {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	if cmd == "version" {
		fmt.Println(version)
		return nil
	}
	dir := env("STATE_DIR", ".state")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	zone, err := time.LoadLocation(env("SCHOOL_TZ", "America/Los_Angeles"))
	if err != nil {
		return err
	}
	a := &app{sessionPath: env("SESSION_FILE", filepath.Join(dir, "session.json")), cache: filepath.Join(dir, "school.ics"), zone: zone}
	switch cmd {
	case "login":
		authenticate := login
		if len(os.Args) > 2 {
			if len(os.Args) != 3 || os.Args[2] != "--default-browser" {
				return errors.New("usage: famly-calendar login [--default-browser]")
			}
			authenticate = defaultBrowserLogin
		}
		s, err := authenticate(ctx)
		if err != nil {
			return err
		}
		now := time.Now().In(zone)
		days, err := s.read(ctx, client, now, 7)
		if err != nil {
			return err
		}
		if _, _, err = calendar(days, now); err != nil {
			return err
		}
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		return save(a.sessionPath, data)
	case "export":
		return a.refresh(ctx)
	case "serve":
		return a.serve(ctx, dir)
	default:
		return errors.New("usage: famly-calendar [login|export|serve|version]")
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}
