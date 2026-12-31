package yt

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// YouTube takes a player request without a visitor id for a bot's, and an id can stop being good.
func TestPlayerAsksForAVisitorFirst(t *testing.T) {
	var mu sync.Mutex
	given, good, players := 0, "", 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/visitor_id") {
			given++
			good = fmt.Sprint("V", given)
			if r.Header.Get("Cookie") != "" {
				good += "-account"
			}
			json.NewEncoder(w).Encode(map[string]any{"responseContext": map[string]any{"visitorData": good}})
			return
		}
		players++
		if v := r.Header.Get("X-Goog-Visitor-Id"); v == "" || v != good {
			json.NewEncoder(w).Encode(map[string]any{"playabilityStatus": map[string]any{
				"status": "LOGIN_REQUIRED", "reason": "Sign in to confirm you’re not a bot"}})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			// a player's own id must not replace the one that works
			"responseContext":   map[string]any{"visitorData": "player"},
			"playabilityStatus": map[string]any{"status": "OK"},
		})
	}))
	defer srv.Close()
	c := New(srv.Client(), "SAPISID=abc; SID=x", "0", "")
	c.MusicBase, c.YTBase = srv.URL, srv.URL
	ask := func(signedIn bool) string {
		t.Helper()
		resp, err := c.askPlayer(context.Background(), http.Header{}, map[string]any{}, signedIn)
		if err != nil {
			t.Fatal(err)
		}
		return str(resp, "playabilityStatus", "status")
	}
	for i := 0; i < 2; i++ {
		if st := ask(false); st != "OK" {
			t.Fatal("anonymous:", st)
		}
	}
	if given != 1 || players != 2 || c.visitor != "" || strings.Contains(c.anonVisitor, "account") {
		t.Fatalf("%d ids for %d requests, account %q, anonymous %q", given, players, c.visitor, c.anonVisitor)
	}
	if st := ask(true); st != "OK" || c.visitor != "V2-account" || c.anonVisitor != "V1" {
		t.Fatalf("signed in: %s, account %q, anonymous %q", st, c.visitor, c.anonVisitor)
	}
	// the anonymous id is no longer good: a new one is had, after one more try
	players = 0
	if st := ask(false); st != "OK" || c.anonVisitor != "V3" || players != 3 {
		t.Fatalf("stale id: %s, %q, %d requests", st, c.anonVisitor, players)
	}
}

// A player request that gets no answer, as on a connection that died, is sent again soon.
func TestPlayerAskedAgain(t *testing.T) {
	old := playerWait
	playerWait = 200 * time.Millisecond
	t.Cleanup(func() { playerWait = old })
	var n atomic.Int32
	_, c := newFake(t, func(ep string, b map[string]any, r *http.Request) any {
		if ep == "player" {
			if n.Add(1) == 1 {
				time.Sleep(time.Second)
			}
		}
		return map[string]any{"playabilityStatus": map[string]any{"status": "OK"}, "streamingData": map[string]any{"adaptiveFormats": []any{
			map[string]any{"itag": 140, "mimeType": "audio/mp4", "url": "https://x/140?expire=4000000000"}}}}
	})
	began := time.Now()
	st, err := c.Resolve(context.Background(), id(6), "m4a")
	if err != nil || st.Itag != 140 || time.Since(began) > 800*time.Millisecond {
		t.Fatalf("%+v %v after %v", st, err, time.Since(began))
	}
}
