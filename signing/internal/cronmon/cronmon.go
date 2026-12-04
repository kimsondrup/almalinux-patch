// Package cronmon reports cron runs to Sentry Crons through its HTTP
// check-in endpoint (https://docs.sentry.io/product/crons/getting-started/http/).
// A run sends "in_progress" when it starts and "ok" or "error" when it ends.
// Every check-in carries the monitor's schedule, so Sentry creates and
// updates the monitor itself; nothing is set up in Sentry by hand. Sentry
// raises an issue when a run fails, runs too long, or does not happen.
//
// A check-in is one JSON POST, so it is written here rather than with
// sentry-go's CaptureCheckIn: that needs sentry-go's client set up with the
// DSN, which would bring the whole SDK into the function zip for this one
// request, while the functions send everything else over OTLP.
package cronmon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Schedule describes one cron job.
type Schedule struct {
	Slug    string // monitor name in Sentry, e.g. kmod-cachefiles-redeployer-update
	Crontab string // as the Scaleway cron trigger has it, in UTC
	// Margin is how late a run may start before it counts as missed.
	Margin time.Duration
	// MaxRuntime is how long a run may stay in progress before it counts as
	// failed.
	MaxRuntime time.Duration
}

// Monitor sends check-ins. A nil *Monitor sends nothing.
type Monitor struct {
	url  string // with {slug}
	http *http.Client
}

// New returns a Monitor for template, the check-in URL with "{slug}" in
// place of the monitor slug:
// https://<host>/api/<project>/cron/{slug}/<public key>/. An empty template
// gives nil: no monitoring.
func New(template string, client *http.Client) (*Monitor, error) {
	if template == "" {
		return nil, nil
	}
	u, err := url.Parse(strings.ReplaceAll(template, "{slug}", "x"))
	if err != nil {
		return nil, errors.New("not a URL")
	}
	if u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || strings.Count(template, "{slug}") != 1 {
		return nil, errors.New("must be an https URL with {slug} once and no user or query")
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &Monitor{url: template, http: client}, nil
}

// CheckIn is one run.
type CheckIn struct {
	m       *Monitor
	s       Schedule
	id      string
	traceID string
	start   time.Time
}

type monitorConfig struct {
	Schedule struct {
		Type  string `json:"type"`
		Value string `json:"value"`
	} `json:"schedule"`
	CheckinMargin int    `json:"checkin_margin"` // minutes
	MaxRuntime    int    `json:"max_runtime"`    // minutes
	Timezone      string `json:"timezone"`
}

type traceContext struct {
	TraceID string `json:"trace_id"`
}

type checkIn struct {
	CheckInID     string                  `json:"check_in_id"`
	Status        string                  `json:"status"`
	Duration      *float64                `json:"duration,omitempty"` // seconds
	MonitorConfig monitorConfig           `json:"monitor_config"`
	Contexts      map[string]traceContext `json:"contexts,omitempty"`
}

// Start reports that a run of s began. traceID, if not empty, links the
// check-in to the run's trace. The CheckIn is returned even when sending
// fails, so the run's end is still reported.
func (m *Monitor) Start(ctx context.Context, s Schedule, traceID string) (*CheckIn, error) {
	if m == nil {
		return nil, nil
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	c := &CheckIn{m: m, s: s, id: hex.EncodeToString(id), traceID: traceID, start: time.Now()}
	return c, c.send(ctx, "in_progress", nil)
}

// Finish reports the run's end: ok, or error when failed.
func (c *CheckIn) Finish(ctx context.Context, failed bool) error {
	if c == nil {
		return nil
	}
	status := "ok"
	if failed {
		status = "error"
	}
	d := time.Since(c.start).Seconds()
	return c.send(ctx, status, &d)
}

func (c *CheckIn) send(ctx context.Context, status string, duration *float64) error {
	body := checkIn{CheckInID: c.id, Status: status, Duration: duration}
	body.MonitorConfig.Schedule.Type = "crontab"
	body.MonitorConfig.Schedule.Value = c.s.Crontab
	body.MonitorConfig.CheckinMargin = int(c.s.Margin.Minutes())
	body.MonitorConfig.MaxRuntime = int(c.s.MaxRuntime.Minutes())
	body.MonitorConfig.Timezone = "UTC"
	if c.traceID != "" {
		body.Contexts = map[string]traceContext{"trace": {TraceID: c.traceID}}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	u := strings.ReplaceAll(c.m.url, "{slug}", url.PathEscape(c.s.Slug))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(data))
	if err != nil {
		return errors.New("sentry check-in: bad URL")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.m.http.Do(req)
	if err != nil {
		// The error names the URL, which holds the key: leave it out.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return fmt.Errorf("sentry check-in %s %s: %w", c.s.Slug, status, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("sentry check-in %s %s: %s", c.s.Slug, status, resp.Status)
	}
	return nil
}
