package source

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"testing"
)

// fakeRTLTCP accepts one client, sends the greeting, collects n commands
// and then streams the given samples.
func fakeRTLTCP(t *testing.T, greeting string, n int, samples []byte) (addr string, cmds chan map[byte]uint32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	cmds = make(chan map[byte]uint32, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.Write([]byte(greeting))
		got := map[byte]uint32{}
		for i := 0; i < n; i++ {
			var c [5]byte
			if _, err := io.ReadFull(conn, c[:]); err != nil {
				break
			}
			got[c[0]] = binary.BigEndian.Uint32(c[1:])
		}
		cmds <- got
		conn.Write(samples)
	}()
	return ln.Addr().String(), cmds
}

func TestRTLTCPManualGain(t *testing.T) {
	samples := []byte{1, 2, 3, 4, 5, 6}
	addr, cmds := fakeRTLTCP(t, "RTL0\x00\x00\x00\x05\x00\x00\x00\x1d", 6, samples)
	r, err := DialRTLTCP(addr, TunerConfig{Frequency: 162_000_000, SampleRate: 1_536_000, Gain: 37.2, PPM: -3})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	want := map[byte]uint32{
		tcpSetFrequency:  162_000_000,
		tcpSetSampleRate: 1_536_000,
		tcpSetPPM:        0xFFFFFFFD, // -3 as two's complement
		tcpSetGainMode:   1,
		tcpSetAGC:        0,
		tcpSetGain:       372,
	}
	got := <-cmds
	for code, arg := range want {
		if got[code] != arg {
			t.Errorf("command %#02x: got %d, want %d", code, got[code], arg)
		}
	}
	buf, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(buf, samples) {
		t.Errorf("samples: got %v, %v", buf, err)
	}
}

func TestRTLTCPAutoGain(t *testing.T) {
	addr, cmds := fakeRTLTCP(t, "RTL0\x00\x00\x00\x05\x00\x00\x00\x1d", 5, nil)
	r, err := DialRTLTCP(addr, TunerConfig{Frequency: 162_000_000, SampleRate: 288_000, AutoGain: true})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got := <-cmds
	if got[tcpSetGainMode] != 0 || got[tcpSetAGC] != 1 {
		t.Errorf("auto gain not requested: %v", got)
	}
	if _, set := got[tcpSetGain]; set {
		t.Error("a manual gain was sent in auto mode")
	}
}

func TestRTLTCPRejectsOtherServers(t *testing.T) {
	addr, _ := fakeRTLTCP(t, "HTTP/1.1 200", 0, nil)
	if _, err := DialRTLTCP(addr, TunerConfig{}); err == nil {
		t.Error("connected to something that is not rtl_tcp")
	}
}
