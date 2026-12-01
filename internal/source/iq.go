package source

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"time"
)

// TunerConfig is what an SDR needs to be told before it produces samples.
type TunerConfig struct {
	Frequency  int     // centre frequency in Hz
	SampleRate int     // IQ samples per second
	Gain       float64 // tuner gain in dB; ignored when AutoGain is set
	AutoGain   bool
	PPM        int // crystal frequency correction, parts per million
}

// All IQ sources deliver interleaved unsigned 8-bit I/Q pairs, the native
// RTL-SDR format, through an io.ReadCloser.

// OpenIQFile opens a recording of raw 8-bit IQ, such as one made with
// rtl_sdr. The name "-" means standard input.
func OpenIQFile(name string) (io.ReadCloser, error) {
	if name == "-" {
		return io.NopCloser(os.Stdin), nil
	}
	return os.Open(name)
}

// rtl_tcp command codes. Each command is one code byte followed by a
// big-endian uint32 argument.
const (
	tcpSetFrequency  = 0x01
	tcpSetSampleRate = 0x02
	tcpSetGainMode   = 0x03
	tcpSetGain       = 0x04
	tcpSetPPM        = 0x05
	tcpSetAGC        = 0x08
)

// DialRTLTCP connects to an rtl_tcp server, configures the tuner and returns
// the sample stream.
func DialRTLTCP(addr string, cfg TunerConfig) (io.ReadCloser, error) {
	conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return nil, err
	}
	// The server greets with a 12-byte header: "RTL0", tuner type and the
	// number of gain steps.
	var hdr [12]byte
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		conn.Close()
		return nil, fmt.Errorf("reading rtl_tcp greeting: %w", err)
	}
	if string(hdr[:4]) != "RTL0" {
		conn.Close()
		return nil, errors.New("not an rtl_tcp server")
	}

	var cmds []byte
	cmd := func(code byte, arg uint32) {
		cmds = append(cmds, code)
		cmds = binary.BigEndian.AppendUint32(cmds, arg)
	}
	cmd(tcpSetSampleRate, uint32(cfg.SampleRate))
	cmd(tcpSetFrequency, uint32(cfg.Frequency))
	cmd(tcpSetPPM, uint32(int32(cfg.PPM)))
	if cfg.AutoGain {
		cmd(tcpSetGainMode, 0)
		cmd(tcpSetAGC, 1)
	} else {
		cmd(tcpSetGainMode, 1)
		cmd(tcpSetAGC, 0)
		cmd(tcpSetGain, uint32(math.Round(cfg.Gain*10))) // tenths of a dB
	}
	if _, err := conn.Write(cmds); err != nil {
		conn.Close()
		return nil, fmt.Errorf("configuring rtl_tcp: %w", err)
	}
	conn.SetDeadline(time.Time{})
	return conn, nil
}
