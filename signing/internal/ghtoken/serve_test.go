package ghtoken

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kimsondrup/almalinux-patch/signing/internal/policy"
)

// tattleBody fails the test if it is read.
type tattleBody struct{ t *testing.T }

func (b tattleBody) Read([]byte) (int, error) {
	b.t.Error("the request body was read")
	return 0, io.EOF
}

func TestServe(t *testing.T) {
	ours := policy.Claims{Repository: "kimsondrup/almalinux-patch", RepositoryOwnerID: "8328984", RunID: "42"}
	largest := strings.Repeat("a", maxTokenBytes)
	const noToken = "a GitHub Actions OIDC token is required"
	// the log record, without its time
	noLog := map[string]any{"level": "WARN", "msg": "rejected a request without a bearer token", "http.response.status_code": 401.0}
	badLog := map[string]any{"level": "WARN", "msg": "rejected a request with an invalid token", "error": "oidc: malformed jwt", "http.response.status_code": 401.0}
	for _, tt := range []struct {
		name, auth string
		verified   []string // the tokens verify was asked about
		status     int
		answer     string         // the answer's error; "" when next answers
		log        map[string]any // the one record logged; nil for none
	}{
		{"no header", "", nil, 401, noToken, noLog},
		{"other scheme", "Basic dXNlcjpwYXNz", nil, 401, noToken, noLog},
		{"empty bearer", "Bearer ", nil, 401, noToken, noLog},
		{"token too large", "Bearer " + largest + "a", nil, 401, noToken, noLog},
		{"invalid token", "Bearer forged", []string{"forged"}, 401, "invalid token: oidc: malformed jwt", badLog},
		{"valid token", "Bearer good", []string{"good"}, 200, "", nil},
		{"largest token", "Bearer " + largest, []string{largest}, 200, "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var verified []string
			verify := func(_ context.Context, raw string) (policy.Claims, error) {
				verified = append(verified, raw)
				if raw == "good" || raw == largest {
					return ours, nil
				}
				return policy.Claims{}, errors.New("oidc: malformed jwt")
			}
			var got []policy.Claims
			next := func(w http.ResponseWriter, _ *http.Request, c policy.Claims) {
				got = append(got, c)
				w.WriteHeader(http.StatusOK)
			}
			var logs bytes.Buffer
			req := httptest.NewRequest("POST", "http://function/sign/module", tattleBody{t})
			if tt.auth != "" {
				req.Header.Set("Authorization", tt.auth)
			}
			rec := httptest.NewRecorder()
			Serve(rec, req, verify, slog.New(slog.NewJSONHandler(&logs, nil)), next)

			if rec.Code != tt.status {
				t.Errorf("status %d, want %d: %s", rec.Code, tt.status, rec.Body)
			}
			if !slices.Equal(verified, tt.verified) {
				t.Errorf("verify was asked about %.20q, want %.20q", verified, tt.verified)
			}
			if tt.answer == "" {
				if len(got) != 1 || got[0] != ours {
					t.Errorf("next got %+v, want the token's claims once", got)
				}
			} else {
				if len(got) != 0 {
					t.Errorf("next was called after a refusal, with %+v", got)
				}
				var answer map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || len(answer) != 1 || answer["error"] != tt.answer {
					t.Errorf(`answer %s, want {"error": %q}`, rec.Body, tt.answer)
				}
			}
			var records []map[string]any
			for line := range strings.Lines(logs.String()) {
				var record map[string]any
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatalf("log line %q: %v", line, err)
				}
				delete(record, "time")
				records = append(records, record)
			}
			var want []map[string]any
			if tt.log != nil {
				want = []map[string]any{tt.log}
			}
			if !reflect.DeepEqual(records, want) {
				t.Errorf("logged %v, want %v", records, want)
			}
		})
	}
}
