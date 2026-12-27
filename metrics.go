package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

var errRejected = errors.New("Famly rejected the session, renew login")

// Keep the last good snapshot's age independent of attempts and process restarts.
type exportMetrics struct {
	mu          sync.Mutex
	lastSuccess int64
	lastAttempt int64
	rejected    int
	failures    uint64
}

func (m *exportMetrics) record(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastAttempt = time.Now().Unix()
	m.rejected = 0
	if err == nil {
		m.lastSuccess = m.lastAttempt
		return
	}
	m.failures++
	if errors.Is(err, errRejected) {
		m.rejected = 1
	}
}

func (m *exportMetrics) serve(w http.ResponseWriter) {
	m.mu.Lock()
	success, attempt, rejected, failures := m.lastSuccess, m.lastAttempt, m.rejected, m.failures
	m.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	fmt.Fprintf(w, `# HELP famly_calendar_last_success_timestamp_seconds Unix time of the last saved export, or zero if none.
# TYPE famly_calendar_last_success_timestamp_seconds gauge
famly_calendar_last_success_timestamp_seconds %d
# HELP famly_calendar_last_attempt_timestamp_seconds Unix time of the last completed export attempt.
# TYPE famly_calendar_last_attempt_timestamp_seconds gauge
famly_calendar_last_attempt_timestamp_seconds %d
# HELP famly_calendar_credentials_rejected Whether the last attempt returned HTTP 401 or 403.
# TYPE famly_calendar_credentials_rejected gauge
famly_calendar_credentials_rejected %d
# HELP famly_calendar_export_failures_total Failed export attempts since startup.
# TYPE famly_calendar_export_failures_total counter
famly_calendar_export_failures_total %d
`, success, attempt, rejected, failures)
}

// Called before starting the HTTP server or refresh loop.
func (a *app) loadCache() {
	f, err := os.Open(a.cache)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return
	}
	a.body.Store(&data)
	a.metrics.lastSuccess = info.ModTime().Unix()
}
