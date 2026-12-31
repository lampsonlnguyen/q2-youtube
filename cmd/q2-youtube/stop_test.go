package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func stopRig(t *testing.T, caps, now string) (*rig, chan struct{}) {
	r := newRig(t, caps)
	ended := make(chan struct{})
	r.d.exit = func() { close(ended) }
	old := pauseWait
	pauseWait = 400 * time.Millisecond
	t.Cleanup(func() { pauseWait = old })
	if now != "" {
		os.WriteFile(r.d.q.nowFile(), []byte(now), 0o644)
	}
	return r, ended
}

func hasEnded(c chan struct{}) bool {
	select {
	case <-c:
		return true
	case <-time.After(1500 * time.Millisecond):
		return false
	}
}

func TestStopRowInSettings(t *testing.T) {
	r, _ := stopRig(t, "now sleep", "")
	for _, row := range r.do("settings").Rows {
		if row.Kind == "action" && row.URI == "stop" && row.Context == "" {
			return
		}
	}
	t.Fatal("no stop row, signed out")
}

// The song playing is paused, and only then does the app end.
func TestStopPausesFirst(t *testing.T) {
	r, ended := stopRig(t, "now sleep", "7\t3\tplaying\t10\t200\n")
	sleep := filepath.Join(r.d.tmp, "q2-youtube.sleep")
	go func() { // the firmware
		for i := 0; i < 100; i++ {
			if b, err := os.ReadFile(sleep); err == nil && strings.HasPrefix(string(b), "until ") {
				os.WriteFile(r.d.q.nowFile(), []byte("7\t3\tpaused\t10\t200\n"), 0o644)
				os.Remove(sleep)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	if rep := r.do("stop"); rep.Status != "" && rep.Status != "ok" {
		t.Fatalf("%+v", rep)
	}
	if !hasEnded(ended) {
		t.Fatal("still running")
	}
	select {
	case <-r.d.stop:
	default:
		t.Fatal("ended without shutdown")
	}
}

// Music that can't be paused keeps the app: ending under it would only start it again.
func TestStopRefusedWhilePlaying(t *testing.T) {
	for _, caps := range []string{"now", "now sleep"} {
		r, ended := stopRig(t, caps, "7\t3\tplaying\t10\t200\n")
		if rep := r.do("stop"); rep.Status != "error" {
			t.Fatalf("%s: %+v", caps, rep)
		}
		if hasEnded(ended) {
			t.Fatalf("%s: ended while playing", caps)
		}
		if exists(filepath.Join(r.d.tmp, "q2-youtube.sleep")) {
			t.Fatalf("%s: the pause asked for is still there", caps)
		}
	}
}

// Another player's music isn't touched.
func TestStopLeavesOtherMusic(t *testing.T) {
	r, ended := stopRig(t, "now sleep", "7\t3\tstopped\t10\t200\n")
	r.do("stop")
	if exists(filepath.Join(r.d.tmp, "q2-youtube.sleep")) {
		t.Fatal("asked for a pause")
	}
	if !hasEnded(ended) {
		t.Fatal("still running")
	}
}

type stuckVideo struct {
	http.RoundTripper
	asked chan struct{}
}

func (s stuckVideo) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasPrefix(r.URL.Path, "/video/") {
		select {
		case s.asked <- struct{}{}:
		default:
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	return s.RoundTripper.RoundTrip(r)
}

// A download under way when the app is stopped is still queued at its next start.
func TestStopKeepsDownload(t *testing.T) {
	r, ended := stopRig(t, "now sleep urls", "")
	r.signIn()
	asked := make(chan struct{}, 1)
	r.d.http = &http.Client{Transport: stuckVideo{r.d.http.Transport, asked}}
	r.d.rebuildClient()
	gone := make(chan struct{})
	go func() { r.d.dl.run(r.d.stop); close(gone) }()
	r.do("dlone", "lib 5")
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("no download")
	}
	r.do("stop")
	if !hasEnded(ended) {
		t.Fatal("still running")
	}
	<-gone
	if q := newDaemon(r.dir, r.card, r.tmp).dl.st.Queue; len(q) != 1 || q[0].ID != vid(5) {
		t.Fatalf("queue after the stop: %+v", q)
	}
}
