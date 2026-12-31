package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Where a song's sound is stuck on its way to Bluetooth headphones, for the card's log. It goes
// YouTube, the relay, the Q2's player (hciplayer), bluealsa, the radio; the lines say how much
// passed each step, so that the one that stopped shows.

const btAgain = 15 * time.Second // the silence is looked at a second time this much later

// steps is what passed the relay, and the player's state: came and given are since the last look.
func (d *daemon) steps(b *btWatch, gone time.Duration) string {
	s := fmt.Sprintf("in %.0f s %d KB came from YouTube and %d KB went to the player", gone.Seconds(),
		(d.came.Load()-b.came)>>10, (d.given.Load()-b.given)>>10)
	if n := playerQueue("/proc/net/tcp"); n >= 0 {
		s += fmt.Sprintf(", which has %d KB it hasn't read", n>>10)
	}
	return s + "; " + playerState("/proc", b.player) + "; bluealsa: " + pcmState()
}

// playerPID is the Q2's player's process, "" when it isn't running.
func playerPID(cpu map[string]int64) string {
	for k := range cpu {
		if pid, ok := strings.CutPrefix(k, "hciplayer "); ok {
			return pid
		}
	}
	return ""
}

// playerState is what the player's process is doing: S asleep, D waiting for a device, R running.
func playerState(proc, pid string) string {
	if pid == "" {
		return "no player running"
	}
	b, _ := os.ReadFile(proc + "/" + pid + "/stat")
	f := strings.Fields(string(b)[strings.LastIndexByte(string(b), ')')+1:])
	if len(f) < 18 {
		return "the player is gone"
	}
	return "player " + pid + " " + f[0] + ", " + f[17] + " threads"
}

// playerQueue is the bytes the relay sent that the player hasn't read, over its connections; -1
// when it has none open.
func playerQueue(file string) int64 {
	b, _ := os.ReadFile(file)
	total := int64(-1)
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l) // sl local remote state tx:rx ...
		if len(f) < 5 || f[2] != relayHex || f[3] != "01" {
			continue
		}
		_, rx, _ := strings.Cut(f[4], ":")
		n, _ := strconv.ParseInt(rx, 16, 64)
		total = max(total, 0) + n
	}
	return total
}

const relayHex = "0100007F:0922" // relayAddr as /proc/net/tcp writes it

var pcmProp = regexp.MustCompile(`"(Mode|Codec|Delay|SoftVolume|Volume)"\s*variant\s+(?:string|uint16|boolean)\s+("[^"]*"|\w+)`)

// pcmState is what bluealsa says of the headphones' sound: Delay is the sound it holds in tenths of
// a millisecond, Volume two bytes, 0x80 in either is mute. Never the headphones' address.
func pcmState() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "dbus-send", "--system", "--print-reply", "--reply-timeout=1500",
		"--dest=org.bluealsa", "/org/bluealsa", "org.bluealsa.Manager1.GetPCMs").Output()
	switch {
	case ctx.Err() != nil:
		return "no answer"
	case err != nil:
		return "not reached"
	}
	return pcmSay(string(out))
}

func pcmSay(out string) string {
	s := ""
	for _, m := range pcmProp.FindAllStringSubmatch(out, -1) {
		s += " " + m[1] + "=" + strings.Trim(m[2], `"`)
	}
	if s == "" {
		return "no headphones"
	}
	return s[1:]
}
