package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUpdateFromCard(t *testing.T) {
	r := newRig(t, "urls now")
	self, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Skip(err)
	}
	put := func(p string, b []byte) { // a ZIP's files all carry the same old date
		os.WriteFile(p, b, 0o755)
		old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		os.Chtimes(p, old, old)
	}
	card, running := filepath.Join(r.dir, "q2-youtube"), filepath.Join(r.tmp, "q2-youtube.bin")
	put(card, self)
	put(running, self)
	u := r.d.newUpdater()
	there, idle, started, stopped := true, true, 0, 0
	u.mounted = func() bool { return there }
	type done struct{}
	u.exec = func(p string) error { started++; panic(done{}) } // exec doesn't come back
	check := func() {
		defer func() {
			if v := recover(); v != nil && v != any(done{}) {
				panic(v)
			}
		}()
		u.check(func() bool { return idle }, func() { stopped++ })
	}
	check()
	there = false
	check()
	there = true
	check()
	if started != 0 {
		t.Fatal("started again on the same version")
	}
	// the same size and date, other contents, while the card was away
	next := append([]byte(nil), self...)
	next[len(next)/2] ^= 1
	there = false
	check()
	put(card, next)
	there, idle = true, false
	check()
	if started != 0 {
		t.Fatal("started again while a song played")
	}
	idle = true
	check()
	b, _ := os.ReadFile(running)
	if started != 1 || stopped != 1 || string(b) != string(next) {
		t.Fatalf("started %d, stopped %d, the new one in place: %v", started, stopped, string(b) == string(next))
	}
	// a copy cut short never replaces what runs
	put(card, self[:len(self)/3])
	check()
	b, _ = os.ReadFile(running)
	if started != 1 || string(b) != string(next) {
		t.Fatal("took a program cut short")
	}
}

func TestCanRestart(t *testing.T) {
	r := newRig(t, "urls now")
	r.signIn()
	if !r.d.canRestart() {
		t.Fatal("not idle at rest")
	}
	r.do("play", "lib 0")
	for state, want := range map[string]bool{"playing": false, "paused": false, "stopped": true} {
		os.WriteFile(r.d.q.nowFile(), []byte(r.d.q.seq+"\t0\t"+state+"\t5\t200"), 0o644)
		if r.d.canRestart() != want {
			t.Errorf("%s: idle %v", state, !want)
		}
	}
}
