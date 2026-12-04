package jsonreply

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestAnswerEndsBeforeTheHandler checks that a client has the whole answer
// while the handler is still busy after writing it, as the functions are
// when they send their telemetry.
func TestAnswerEndsBeforeTheHandler(t *testing.T) {
	read := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Write(w, http.StatusOK, map[string]string{"result": "ok"})
		_ = http.NewResponseController(w).Flush()
		select {
		case <-read:
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got := make(chan []byte, 1)
	go func() {
		body, _ := io.ReadAll(resp.Body)
		got <- body
	}()
	select {
	case body := <-got:
		close(read)
		if string(body) != `{"result":"ok"}`+"\n" {
			t.Errorf("answer %q", body)
		}
	case <-time.After(2 * time.Second):
		close(read)
		t.Fatal("the answer did not end until the handler returned")
	}
}
