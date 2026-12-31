package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStuckWhere(t *testing.T) {
	dir := t.TempDir()
	tcp := filepath.Join(dir, "tcp")
	os.WriteFile(tcp, []byte(`  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid
   0: 0100007F:0922 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 1
   1: 0100007F:C001 0100007F:0922 01 00000000:0000C800 00:00000000 00000000     0        0 2
   2: 0100007F:0922 0100007F:C001 01 00000100:00000000 00:00000000 00000000  1000        0 3
   3: 0100007F:C000 0100007F:0922 06 00000000:00000400 00:00000000 00000000     0        0 4
`), 0o600)
	if n := playerQueue(tcp); n != 0xc800 {
		t.Errorf("the player's queue: %d", n)
	}
	if n := playerQueue(dir + "/none"); n != -1 {
		t.Errorf("no connection: %d", n)
	}
	os.Mkdir(dir+"/77", 0o700)
	os.WriteFile(dir+"/77/stat", []byte("77 (hci player) D 1 77 77 0 -1 0 0 0 0 0 5 6 0 0 15 -5 9 0 100 0 0\n"), 0o600)
	if s := playerState(dir, "77"); s != "player 77 D, 9 threads" {
		t.Errorf("state: %q", s)
	}
	if s := playerState(dir, "78"); s != "the player is gone" {
		t.Errorf("state: %q", s)
	}
	if p := playerPID(map[string]int64{"demo 1": 4, "hciplayer 77": 1, "pgpgin": 3}); p != "77" {
		t.Errorf("pid %q", p)
	}
	s := pcmSay(`   array [
      dict entry(
         object path "/org/bluealsa/hci0/dev_AA_BB_CC_DD_EE_FF/a2dpsrc/sink"
         array [
            dict entry(
               string "Device"
               variant                   object path "/org/bluez/hci0/dev_AA_BB_CC_DD_EE_FF"
            )
            dict entry(
               string "Codec"
               variant                   string "AAC"
            )
            dict entry(
               string "Delay"
               variant                   uint16 1500
            )
            dict entry(
               string "SoftVolume"
               variant                   boolean false
            )
            dict entry(
               string "Volume"
               variant                   uint16 32639
            )`)
	if s != "Codec=AAC Delay=1500 SoftVolume=false Volume=32639" || strings.Contains(s, "AA_BB") {
		t.Errorf("bluealsa: %q", s)
	}
	if s := pcmSay("   array [\n   ]\n"); s != "no headphones" {
		t.Errorf("bluealsa without a PCM: %q", s)
	}
}
