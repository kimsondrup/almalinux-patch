package cronmon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCheckIns(t *testing.T) {
	var paths []string
	var bodies []map[string]any
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s %s", r.Method, r.Header.Get("Content-Type"))
		}
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Error(err)
		}
		paths = append(paths, r.URL.Path)
		bodies = append(bodies, m)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	m, err := New(srv.URL+"/api/7/cron/{slug}/publickey/", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	s := Schedule{Slug: "kmod-update", Crontab: "17 */6 * * *", Margin: 30 * time.Minute, MaxRuntime: 15 * time.Minute}
	c, err := m.Start(context.Background(), s, "8f431b7aa08441bbbd5a0100fd91f9fe")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(context.Background(), true); err != nil {
		t.Fatal(err)
	}

	if len(bodies) != 2 || paths[0] != "/api/7/cron/kmod-update/publickey/" || paths[1] != paths[0] {
		t.Fatalf("paths %v", paths)
	}
	start, end := bodies[0], bodies[1]
	if start["status"] != "in_progress" || end["status"] != "error" {
		t.Errorf("statuses %v, %v", start["status"], end["status"])
	}
	id, _ := start["check_in_id"].(string)
	if len(id) != 32 || end["check_in_id"] != id {
		t.Errorf("check-in IDs %v, %v", start["check_in_id"], end["check_in_id"])
	}
	if _, ok := start["duration"]; ok {
		t.Error("duration at the start")
	}
	if _, ok := end["duration"].(float64); !ok {
		t.Error("no duration at the end")
	}
	cfg, _ := json.Marshal(end["monitor_config"])
	if string(cfg) != `{"checkin_margin":30,"max_runtime":15,"schedule":{"type":"crontab","value":"17 */6 * * *"},"timezone":"UTC"}` {
		t.Errorf("monitor_config %s", cfg)
	}
	trace, _ := json.Marshal(end["contexts"])
	if string(trace) != `{"trace":{"trace_id":"8f431b7aa08441bbbd5a0100fd91f9fe"}}` {
		t.Errorf("contexts %s", trace)
	}
}

func TestOff(t *testing.T) {
	m, err := New("", nil)
	if m != nil || err != nil {
		t.Fatal(m, err)
	}
	c, err := m.Start(context.Background(), Schedule{}, "")
	if c != nil || err != nil {
		t.Fatal(c, err)
	}
	if err := c.Finish(context.Background(), false); err != nil {
		t.Fatal(err)
	}
}

func TestBadURLs(t *testing.T) {
	for _, u := range []string{
		"http://o1.ingest.sentry.io/api/7/cron/{slug}/key/",
		"https://o1.ingest.sentry.io/api/7/cron/x/key/",
		"https://o1.ingest.sentry.io/api/7/cron/{slug}/{slug}/",
		"https://o1.ingest.sentry.io/api/7/cron/{slug}/key/?a=b",
		"https:///api/7/cron/{slug}/key/",
	} {
		if _, err := New(u, nil); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
}

func TestErrorsHideTheKey(t *testing.T) {
	m, err := New("https://127.0.0.1:1/api/7/cron/{slug}/secretkey/", &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Start(context.Background(), Schedule{Slug: "s"}, "")
	if err == nil || strings.Contains(err.Error(), "secretkey") {
		t.Fatalf("error %v", err)
	}
}
