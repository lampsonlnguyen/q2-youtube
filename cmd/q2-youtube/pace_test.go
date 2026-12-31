package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// paced feeds checkPace a minute of .now whose position moves at speed, and returns the card's log.
func paced(t *testing.T, state string, speed float64) string {
	r := newRig(t, "urls")
	now := filepath.Join(t.TempDir(), "now")
	began := time.Now()
	for s := 0; s <= 70; s += 2 {
		os.WriteFile(now, []byte(fmt.Sprintf("7\t3\t%s\t%d\t240\n", state, int(float64(s)*speed)/5*5)), 0o644)
		r.d.checkPace(now, "7", began.Add(time.Duration(s)*time.Second))
	}
	b, _ := os.ReadFile(r.d.path("log.txt"))
	return string(b)
}

func TestPace(t *testing.T) {
	for _, c := range []struct {
		state string
		speed float64
		lines int
	}{{"playing", 1, 0}, {"playing", 0.4, 1}, {"playing", 0, 1}, {"paused", 0, 0}} {
		if s := paced(t, c.state, c.speed); strings.Count(s, "slow:") != c.lines {
			t.Errorf("%s at %v: log %q", c.state, c.speed, s)
		}
	}
}

func TestBusiest(t *testing.T) {
	was := map[string]int64{"bluealsa 90": 100, "hciplayer 80": 50, "demo 70": 9}
	is := map[string]int64{"bluealsa 90": 2500, "hciplayer 80": 650, "demo 70": 9}
	if s := busiest(was, is, 30*time.Second); s != " bluealsa 80% hciplayer 20%" {
		t.Fatal(s)
	}
	if len(cpuTimes()) == 0 || memFree() <= 0 {
		t.Fatal("nothing read from /proc")
	}
}

// A song that stops partway is logged; one that ends is not.
func TestPaceStopped(t *testing.T) {
	for at, lines := range map[int]int{45: 1, 238: 0} {
		r := newRig(t, "urls")
		now, began := filepath.Join(t.TempDir(), "now"), time.Now()
		for i, state := range []string{"playing", "playing", "stopped", "stopped"} {
			os.WriteFile(now, []byte(fmt.Sprintf("7\t3\t%s\t%d\t240\n", state, at)), 0o644)
			r.d.checkPace(now, "7", began.Add(time.Duration(i)*2*time.Second))
		}
		b, _ := os.ReadFile(r.d.path("log.txt"))
		if strings.Count(string(b), "stopped at") != lines {
			t.Errorf("at %d s: log %q", at, b)
		}
	}
}

func TestDisk(t *testing.T) {
	was := cpuTimes()
	if _, ok := was["pgpgin"]; !ok {
		t.Skip("no /proc/vmstat")
	}
	is := cpuTimes()
	is["pgpgin"] = was["pgpgin"] + 7
	if s := disk(was, is); !strings.HasPrefix(s, "7 KB read, ") {
		t.Errorf("disk: %q", s)
	}
	if s := busiest(map[string]int64{}, is, time.Millisecond); strings.Contains(s, "pgp") {
		t.Errorf("a count among the processes: %q", s)
	}
	if s := disk(nil, is); s != "" {
		t.Errorf("without a first look: %q", s)
	}
}
