// Package sentrydsn turns a Sentry DSN into the settings the functions
// read: the OTLP endpoint and header for traces and logs
// (https://docs.sentry.io/concepts/otlp/), and the Crons check-in URL
// (https://docs.sentry.io/product/crons/getting-started/http/).
//
// Only the DSN's public key is used. Errors never repeat the DSN.
package sentrydsn

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// Settings are the secret variables made from a DSN.
type Settings struct {
	// OTLPEndpoint is OTEL_EXPORTER_OTLP_ENDPOINT: the exporters append
	// /v1/traces and /v1/logs.
	OTLPEndpoint string
	// OTLPHeaders is OTEL_EXPORTER_OTLP_HEADERS, in the OpenTelemetry format.
	OTLPHeaders string
	// CronURL is CRON_MONITOR_URL, with {slug} for the monitor.
	CronURL string
}

var (
	keyRE     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	projectRE = regexp.MustCompile(`^[0-9]+$`)
)

// Parse reads dsn: https://<public key>@<host>[/<path>]/<project ID>.
func Parse(dsn string) (Settings, error) {
	u, err := url.Parse(strings.TrimSpace(dsn))
	if err != nil {
		return Settings{}, errors.New("the DSN is not a URL")
	}
	if u.Scheme != "https" || u.Host == "" || u.User == nil || u.RawQuery != "" || u.Fragment != "" {
		return Settings{}, errors.New("the DSN must look like https://<public key>@<host>/<project ID>")
	}
	key := u.User.Username()
	if !keyRE.MatchString(key) {
		return Settings{}, errors.New("the DSN's public key is not 32 hex digits")
	}
	i := strings.LastIndex(u.Path, "/")
	if i < 0 || !projectRE.MatchString(u.Path[i+1:]) {
		return Settings{}, errors.New("the DSN does not end in a numeric project ID")
	}
	base := "https://" + u.Host + u.Path[:i] + "/api/" + u.Path[i+1:]
	return Settings{
		OTLPEndpoint: base + "/integration/otlp",
		OTLPHeaders:  "x-sentry-auth=" + url.PathEscape("sentry sentry_key="+key),
		CronURL:      base + "/cron/{slug}/" + key + "/",
	}, nil
}
