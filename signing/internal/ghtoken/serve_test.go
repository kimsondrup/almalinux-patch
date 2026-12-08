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
	const (
		noToken = "a GitHub Actions OIDC token is required"
		noLog   = "rejected a request without a bearer token"
		badLog  = "rejected a request with an invalid token"
	)
	for _, tt := range []struct {
		name, auth string
		verified   []string // the tokens verify was asked about
		status     int
		answer     string // the answer's error; "" when next answers
		log        string // the one line logged; "" for none
	}{
		{"no header", "", nil, 401, noToken, noLog},
		{"other scheme", "Basic dXNlcjpwYXNz", nil, 401, noToken, noLog},
		{"empty bearer", "Bearer ", nil, 401, noToken, noLog},
		{"token too large", "Bearer " + largest + "a", nil, 401, noToken, noLog},
		{"invalid token", "Bearer forged", []string{"forged"}, 401, "invalid token: oidc: malformed jwt", badLog},
		{"valid token", "Bearer good", []string{"good"}, 200, "", ""},
		{"largest token", "Bearer " + largest, []string{largest}, 200, "", ""},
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
			var lines []string
			for line := range strings.Lines(logs.String()) {
				var l struct {
					Msg    string
					Status int `json:"http.response.status_code"`
				}
				if err := json.Unmarshal([]byte(line), &l); err != nil || l.Status != 401 {
					t.Errorf("log line %s has no status 401", line)
				}
				lines = append(lines, l.Msg)
			}
			if tt.log == "" && len(lines) != 0 || tt.log != "" && (len(lines) != 1 || lines[0] != tt.log) {
				t.Errorf("logged %q, want %q", lines, tt.log)
			}
		})
	}
}
