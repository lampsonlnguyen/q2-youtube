package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// What the Bluetooth radio does while a song plays, for the card's log: when the headphones' link
// goes, and when the song moves on but no sound leaves for them. The kernel counts the bytes it
// sends (HCIGETDEVINFO, which needs no root); 256 kbps AAC is some 35 KB/s.

const (
	btCheck = 6 * time.Second // longer than the 5 s steps of the firmware's .now
	btQuiet = 2 << 10         // bytes a second that can't be music
)

type btWatch struct {
	linked bool
	song   string
	sec    int
	sent   uint32
	at     time.Time
	quiet  bool
	since  time.Time        // when quiet began, zero once looked at again
	cpu    map[string]int64 // cpuTimes at the last look but one or two
	cpuAt  time.Time
	came   int64 // d.came and d.given at cpuAt
	given  int64
	player string // the player's process
}

// btLinked is whether a device is linked: the kernel lists hci0:<handle> beside hci0.
func btLinked() bool {
	l, _ := filepath.Glob("/sys/class/bluetooth/hci0:*")
	return len(l) > 0
}

// btSent is the bytes hci0 has sent since it came up (it wraps).
func btSent() (uint32, bool) {
	const afBluetooth, btprotoHCI = 31, 1
	fd, err := syscall.Socket(afBluetooth, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, btprotoHCI)
	if err != nil {
		return 0, false
	}
	defer syscall.Close(fd)
	// struct hci_dev_info, 92 bytes, dev_id 0 at its start; its last word is stat.byte_tx
	var info [92]byte
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), hciGetDevInfo, uintptr(unsafe.Pointer(&info[0])))
	if e != 0 {
		return 0, false
	}
	return binary.NativeEndian.Uint32(info[88:]), true
}

// check takes one look: line is what to log, "" for nothing.
func (b *btWatch) check(now time.Time, linked bool, sent uint32, counted bool, song string, sec int) (line string) {
	was := b.linked
	b.linked = linked
	if was && !linked && song != "" {
		line = "bluetooth: the headphones' link went at " + strconv.Itoa(sec) + " s of the song"
	} else if !was && linked && song != "" {
		line = "bluetooth: headphones linked"
	}
	if !linked || !counted || song == "" || song != b.song || sec < b.sec {
		b.song, b.sec, b.sent, b.at = song, sec, sent, now
		if !linked {
			b.quiet = false
		}
		return line
	}
	gone := now.Sub(b.at)
	if gone < btCheck {
		return line
	}
	rate := int64(sent-b.sent) * 1000 / gone.Milliseconds()
	moved := sec - b.sec
	b.sec, b.sent, b.at = sec, sent, now
	switch quiet := rate < btQuiet; {
	case quiet && !b.quiet:
		b.quiet, b.since = true, now
		line = "bluetooth: no sound leaves for the headphones at " + strconv.Itoa(sec) + " s of the song (it moved " +
			strconv.Itoa(moved) + " s in " + strconv.Itoa(int(gone/time.Second)) + " s; " + strconv.FormatInt(rate, 10) + " bytes/s sent)"
	case quiet && !b.since.IsZero() && now.Sub(b.since) >= btAgain:
		b.since = time.Time{}
		line = "bluetooth: still no sound at " + strconv.Itoa(sec) + " s of the song"
	case !quiet && b.quiet:
		b.quiet = false
		line = "bluetooth: sound leaves again (" + strconv.FormatInt(rate>>10, 10) + " KB/s)"
	}
	return line
}

// watchBluetooth is one look at the radio and at the firmware's .now.
func (d *daemon) watchBluetooth(b *btWatch) {
	song, sec := "", 0
	raw, _ := os.ReadFile(d.q.nowFile())
	if f := strings.Split(strings.TrimSpace(string(raw)), "\t"); len(f) >= 4 && f[2] == "playing" {
		song = f[0] + " " + f[1]
		sec, _ = strconv.Atoi(f[3])
	}
	linked := btLinked()
	d.linked.Store(linked)
	var sent uint32
	counted := false
	if linked && song != "" {
		sent, counted = btSent()
	}
	now := time.Now()
	line := b.check(now, linked, sent, counted, song, sec)
	if song == "" {
		b.cpu = nil
		return
	}
	first := b.cpu == nil
	if line == "" && !first && now.Sub(b.cpuAt) < btCheck {
		return
	}
	cpu := cpuTimes()
	was := b.player
	b.player = playerPID(cpu)
	if was != "" && b.player != was {
		d.cardLog("the Q2's player ended at %d s of the song or before (process %s, now %s)", sec, was, b.player)
	}
	if line != "" {
		gone := now.Sub(b.cpuAt)
		if first {
			gone = 0
		}
		d.cardLog("%s; %s; %s", line, d.steps(b, gone), d.load(b.cpu, cpu, gone))
	}
	b.cpu, b.cpuAt, b.came, b.given = cpu, now, d.came.Load(), d.given.Load()
}
