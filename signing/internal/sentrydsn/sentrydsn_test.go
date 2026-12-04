package sentrydsn

import (
	"strings"
	"testing"

	"github.com/kimsondrup/almalinux-patch/signing/internal/cronmon"
	"github.com/kimsondrup/almalinux-patch/signing/otlpproxy"
)

const key = "0123456789abcdef0123456789abcdef"

func TestParse(t *testing.T) {
	for dsn, want := range map[string]Settings{
		"https://" + key + "@o42.ingest.de.sentry.io/4507": {
			OTLPEndpoint: "https://o42.ingest.de.sentry.io/api/4507/integration/otlp",
			OTLPHeaders:  "x-sentry-auth=sentry%20sentry_key=" + key,
			CronURL:      "https://o42.ingest.de.sentry.io/api/4507/cron/{slug}/" + key + "/",
		},
		" https://" + key + "@sentry.example.com/sentry/7\n": {
			OTLPEndpoint: "https://sentry.example.com/sentry/api/7/integration/otlp",
			OTLPHeaders:  "x-sentry-auth=sentry%20sentry_key=" + key,
			CronURL:      "https://sentry.example.com/sentry/api/7/cron/{slug}/" + key + "/",
		},
	} {
		got, err := Parse(dsn)
		if err != nil {
			t.Errorf("%q: %v", dsn, err)
			continue
		}
		if got != want {
			t.Errorf(`%q:
 got %+v
want %+v`, dsn, got, want)
		}
		// The functions accept what Parse makes.
		h, err := otlpproxy.ParseHeaders(got.OTLPHeaders)
		if err != nil || h.Get("X-Sentry-Auth") != "sentry sentry_key="+key {
			t.Errorf("%q: headers %v, %v", dsn, h, err)
		}
		if _, err := otlpproxy.NewServer(otlpproxy.Config{Endpoint: got.OTLPEndpoint, Headers: got.OTLPHeaders}); err != nil {
			t.Errorf("%q: %v", dsn, err)
		}
		if _, err := cronmon.New(got.CronURL, nil); err != nil {
			t.Errorf("%q: %v", dsn, err)
		}
	}
}

func TestBadDSNs(t *testing.T) {
	for _, dsn := range []string{
		"",
		"http://" + key + "@o42.ingest.sentry.io/4507",
		"https://o42.ingest.sentry.io/4507",
		"https://notakey@o42.ingest.sentry.io/4507",
		"https://" + key + "@o42.ingest.sentry.io/",
		"https://" + key + "@o42.ingest.sentry.io/abc",
		"https://" + key + "@o42.ingest.sentry.io/4507?x=1",
		"https://" + key + "@/4507",
		"https://" + key + "@o42.ingest.sentry.io:bad/4507",
	} {
		_, err := Parse(dsn)
		if err == nil {
			t.Errorf("%q accepted", dsn)
			continue
		}
		if strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "o42") {
			t.Errorf("%q: the error repeats the DSN: %v", dsn, err)
		}
	}
}
