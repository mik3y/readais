package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"github.com/mik3y/readais/internal/aistest"
)

// Two real messages: a position report that fits one sentence and a static
// data report that needs two.
const (
	positionPayload = "177KQJ5000G?tO`K>RA1wUbN0TKH"
	staticPayload   = "55P5TL01VIaAL@7WKO@mBplU@<PDhh000000001S;AJ::4A80?4i@E531@0000000000000"

	positionOnA = "!AIVDM,1,1,,A,177KQJ5000G?tO`K>RA1wUbN0TKH,0*5F"
	staticOnB1  = "!AIVDM,2,1,0,B,55P5TL01VIaAL@7WKO@mBplU@<PDhh000000001S;AJ::4A80?4i@E53,0*3D"
	staticOnB2  = "!AIVDM,2,2,0,B,1@0000000000000,2*56"
)

const testRate = 288_000

// testIQ is a short capture holding the position report on channel A
// followed by the static report on channel B.
func testIQ() []byte {
	sig := aistest.NewSignal(testRate, testRate/2)
	sig.Add(aistest.Burst{Data: aistest.Dearmor(positionPayload, 0), Start: testRate / 100, Offset: -25000, Amplitude: 0.3})
	sig.Add(aistest.Burst{Data: aistest.Dearmor(staticPayload, 2), Start: testRate * 3 / 10, Offset: +25000, Amplitude: 0.3})
	sig.AddNoise(0.01, rand.New(rand.NewSource(1)))
	return sig.U8()
}

// syncBuffer is a bytes.Buffer that may be written and read concurrently.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// readais runs the program to completion and returns what it printed.
func readais(t *testing.T, stdin io.Reader, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err = run(context.Background(), args, stdin, &out, &errOut)
	return out.String(), errOut.String(), err
}

func writeIQFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "capture.iq")
	if err := os.WriteFile(path, testIQ(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestIQFileToNMEA(t *testing.T) {
	stdout, stderr, err := readais(t, nil, "-iq-file", writeIQFile(t), "-sample-rate", "288000")
	if err != nil {
		t.Fatal(err)
	}
	want := positionOnA + "\r\n" + staticOnB1 + "\r\n" + staticOnB2 + "\r\n"
	if stdout != want {
		t.Errorf("stdout:\n%q\nwant:\n%q", stdout, want)
	}
	if !strings.Contains(stderr, "2 messages received") {
		t.Errorf("no summary in stderr: %q", stderr)
	}
}

// dribble delivers its data in small, odd-sized reads, the way a pipe may.
type dribble struct{ data []byte }

func (d *dribble) Read(p []byte) (int, error) {
	if len(d.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, d.data[:min(len(d.data), 4099)])
	d.data = d.data[n:]
	return n, nil
}

func TestStdinToJSON(t *testing.T) {
	stdout, stderr, err := readais(t, &dribble{testIQ()},
		"-iq-file", "-", "-sample-rate", "288000", "-format", "json", "-quiet")
	if err != nil {
		t.Fatal(err)
	}
	if stderr != "" {
		t.Errorf("-quiet still wrote to stderr: %q", stderr)
	}
	type record struct {
		Time    time.Time
		Channel string
		Type    int
		MMSI    uint32
		NMEA    []string
		Message map[string]any
		Signal  *struct {
			Level, Noise, SNR float64
			FreqError         float64 `json:"freq_error"`
		}
	}
	var got []record
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		var r record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("bad JSON line %q: %v", line, err)
		}
		got = append(got, r)
	}
	if len(got) != 2 {
		t.Fatalf("got %d messages, want 2", len(got))
	}
	if r := got[0]; r.Channel != "A" || r.Type != 1 || r.MMSI != 477553000 ||
		len(r.NMEA) != 1 || r.NMEA[0] != positionOnA || r.Message["NavigationalStatus"] != 5.0 || r.Time.IsZero() {
		t.Errorf("position report came out as %+v", r)
	}
	// Messages decoded from IQ say how well they were received.
	if s := got[1].Signal; s == nil || s.SNR < 20 || s.SNR > 45 || s.Level > -5 || s.Level < -20 ||
		math.Abs(s.SNR-(s.Level-s.Noise)) > 0.11 || math.Abs(s.FreqError) > 100 {
		t.Errorf("signal came out as %+v", got[1].Signal)
	}
	if r := got[1]; r.Channel != "B" || r.Type != 5 || r.MMSI != 369190000 ||
		len(r.NMEA) != 2 || r.Message["Name"] != "MT.MITCHELL" {
		t.Errorf("static report came out as %+v", r)
	}
}

func TestAudioFile(t *testing.T) {
	// Discriminator audio is what the demodulator produces internally, so
	// it is easiest to obtain here from a WAV made by a known-good path:
	// FM-demodulate a clean synthetic burst centred on zero.
	sig := aistest.NewSignal(48000, 48000/5)
	sig.Add(aistest.Burst{Data: aistest.Dearmor(positionPayload, 0), Start: 480, Amplitude: 0.5})
	pcm := make([]byte, 0, 2*len(sig.Samples))
	prev := complex64(1)
	for _, s := range sig.Samples {
		d := s * complex(real(prev), -imag(prev))
		prev = s
		v := int16(0)
		if d != 0 {
			v = int16(8000 * phase(d))
		}
		pcm = binary.LittleEndian.AppendUint16(pcm, uint16(v))
	}

	raw := filepath.Join(t.TempDir(), "audio.raw")
	os.WriteFile(raw, pcm, 0o600)
	stdout, _, err := readais(t, nil, "-audio-file", raw, "-audio-layout", "b")
	if err != nil {
		t.Fatal(err)
	}
	if want := "!AIVDM,1,1,,B," + positionPayload + ",0*"; !strings.HasPrefix(stdout, want) {
		t.Errorf("raw audio: got %q, want a sentence starting %q", stdout, want)
	}

	// The same samples with a WAV header, on standard input.
	var wav bytes.Buffer
	wav.WriteString("RIFF")
	binary.Write(&wav, binary.LittleEndian, uint32(36+len(pcm)))
	wav.WriteString("WAVEfmt ")
	// Chunk size, PCM, mono, sample rate, byte rate, frame size, bits.
	for _, v := range []any{uint32(16), uint16(1), uint16(1), uint32(48000), uint32(96000), uint16(2), uint16(16)} {
		binary.Write(&wav, binary.LittleEndian, v)
	}
	wav.WriteString("data")
	binary.Write(&wav, binary.LittleEndian, uint32(len(pcm)))
	wav.Write(pcm)
	stdout, _, err = readais(t, &wav, "-audio-file", "-")
	if err != nil {
		t.Fatal(err)
	}
	if stdout != positionOnA+"\r\n" {
		t.Errorf("WAV audio: got %q", stdout)
	}
}

var servingRE = regexp.MustCompile(`serving (AIVDM sentences|JSON messages) on (\S+)`)

// TestDaemonServesSockets feeds the program through a pipe while clients
// are attached to a TCP socket and a Unix socket.
func TestDaemonServesSockets(t *testing.T) {
	dir, err := os.MkdirTemp("", "readais")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "json.sock")

	stdin, feed := io.Pipe()
	var stdout bytes.Buffer
	stderr := &syncBuffer{}
	done := make(chan error, 1)
	go func() {
		done <- run(context.Background(), []string{
			"-iq-file", "-", "-sample-rate", "288000",
			"-daemon", "-listen", "127.0.0.1:0", "-listen-json", sock,
		}, stdin, &stdout, stderr)
	}()

	// The log says which port was picked.
	var tcpAddr string
	for deadline := time.Now().Add(10 * time.Second); tcpAddr == ""; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("sockets never came up: %s", stderr.String())
		}
		if m := servingRE.FindAllStringSubmatch(stderr.String(), -1); len(m) == 2 {
			tcpAddr = m[0][2]
		}
	}
	nmeaConn, err := net.Dial("tcp", tcpAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer nmeaConn.Close()
	jsonConn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer jsonConn.Close()

	// A client only receives what is decoded after the program has taken
	// note of it, and there is no way to see that from outside. So keep
	// replaying the capture until both clients have heard something.
	var wg sync.WaitGroup
	var nmeaLines, jsonLines []string
	first := make(chan struct{}, 2)
	collect := func(conn net.Conn, lines *[]string) {
		defer wg.Done()
		conn.SetDeadline(time.Now().Add(30 * time.Second))
		for sc := bufio.NewScanner(conn); sc.Scan(); {
			if len(*lines) == 0 {
				first <- struct{}{}
			}
			*lines = append(*lines, sc.Text())
		}
	}
	wg.Add(2)
	go collect(nmeaConn, &nmeaLines)
	go collect(jsonConn, &jsonLines)

	iq := testIQ()
	for heard := 0; heard < 2; {
		if _, err := feed.Write(iq); err != nil {
			t.Fatal(err)
		}
		select {
		case <-first:
			heard++
		case <-time.After(20 * time.Millisecond):
		}
	}
	feed.Close() // end of input: the program flushes its clients and exits

	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wg.Wait()

	if stdout.Len() != 0 {
		t.Errorf("-daemon wrote to stdout: %q", stdout.String())
	}
	if len(nmeaLines) < 3 {
		t.Fatalf("TCP client got %d lines", len(nmeaLines))
	}
	for _, line := range nmeaLines {
		if !strings.HasPrefix(line, "!AIVDM,") {
			t.Errorf("TCP client got %q", line)
		}
	}
	if len(jsonLines) < 2 {
		t.Fatalf("Unix client got %d lines", len(jsonLines))
	}
	for _, line := range jsonLines {
		var r struct{ MMSI uint32 }
		if err := json.Unmarshal([]byte(line), &r); err != nil || (r.MMSI != 477553000 && r.MMSI != 369190000) {
			t.Errorf("Unix client got %q (%v)", line, err)
		}
	}
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Errorf("socket file was left behind (%v)", err)
	}
}

// TestRTLTCP runs against a stand-in for an rtl_tcp server.
func TestRTLTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.Write([]byte("RTL0\x00\x00\x00\x05\x00\x00\x00\x1d"))
		// Take in the tuner commands before sending anything: six of
		// them for a manual gain, five bytes each. Closing a connection
		// with unread data in it makes the other end see a reset, not a
		// clean end of stream.
		if _, err := io.ReadFull(conn, make([]byte, 6*5)); err != nil {
			return
		}
		conn.Write(testIQ())
	}()
	stdout, _, err := readais(t, nil, "-rtl-tcp", ln.Addr().String(), "-sample-rate", "288000", "-gain", "40.2")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stdout, positionOnA+"\r\n"+staticOnB1+"\r\n") {
		t.Errorf("got %q", stdout)
	}
}

// TestInterrupt checks that a signal ends the program even while it is
// waiting for input.
func TestInterrupt(t *testing.T) {
	stdin, feed := io.Pipe()
	defer feed.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"-iq-file", "-", "-quiet"}, stdin, io.Discard, io.Discard)
	}()
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("interrupted run returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still running after being interrupted")
	}
}

// fakeTerminal is an in-memory terminal that can be read while the
// program draws on it, which tcell's simulation screen alone does not allow.
type fakeTerminal struct {
	tcell.SimulationScreen
	mu sync.Mutex
}

func newFakeTerminal() *fakeTerminal {
	return &fakeTerminal{SimulationScreen: tcell.NewSimulationScreen("UTF-8")}
}

func (f *fakeTerminal) Init() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.SimulationScreen.Init()
}

func (f *fakeTerminal) Show() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.SimulationScreen.Show()
}

func (f *fakeTerminal) Sync() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.SimulationScreen.Sync()
}

func (f *fakeTerminal) Fini() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.SimulationScreen.Fini()
}

// text returns what the terminal is showing.
func (f *fakeTerminal) text() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	cells, w, _ := f.GetContents()
	var sb strings.Builder
	for i, c := range cells {
		if len(c.Runes) > 0 {
			sb.WriteRune(c.Runes[0])
		}
		if (i+1)%w == 0 {
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

// TestTUI decodes a capture into the full-screen display, checks what it
// shows and then quits it from the keyboard.
func TestTUI(t *testing.T) {
	screen := newFakeTerminal()
	testScreen = screen
	defer func() { testScreen = nil }()

	var stdout bytes.Buffer
	stderr := &syncBuffer{}
	done := make(chan error, 1)
	go func() {
		done <- run(context.Background(), []string{
			"-iq-file", writeIQFile(t), "-sample-rate", "288000",
			"-format", "tui", "-location", "47.6,-122.33",
		}, nil, &stdout, stderr)
	}()

	// Both messages are decoded within moments; the display then redraws
	// twice a second.
	wants := []string{"noise -5", "dBFS", " dB ", "2 vessels", "477553000", "Moored", "47.5828°N 122.3458°W", "nm SW",
		"369190000", "MT.MITCHELL", "SEATTLE", "End of input",
		" Log ", "receiving from", staticOnB2, "end of input: 2 messages received"}
	var text string
	widened := false
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		text = screen.text()
		if !widened && strings.Contains(text, "readais") {
			// The simulated terminal starts at 80 columns, which is too
			// narrow for every column. Widen it once the display is up.
			screen.SetSize(140, 20)
			widened = true
		}
		missing := ""
		for _, want := range wants {
			if !strings.Contains(text, want) {
				missing = want
			}
		}
		if missing == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%q never appeared on screen:\n%s\nstderr: %s", missing, text, stderr.String())
		}
	}

	screen.InjectKey(tcell.KeyRune, 'q', tcell.ModNone)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("q did not quit")
	}
	if stdout.Len() != 0 {
		t.Errorf("the display mode also printed: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "2 messages received") {
		t.Errorf("no summary after the display closed: %q", stderr.String())
	}
}

// TestTUIInterrupted checks that a signal closes the display while the
// input is still open.
func TestTUIInterrupted(t *testing.T) {
	screen := newFakeTerminal()
	testScreen = screen
	defer func() { testScreen = nil }()

	stdin, feed := io.Pipe()
	defer feed.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"-iq-file", "-", "-format", "tui"}, stdin, io.Discard, io.Discard)
	}()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(screen.text(), "Nothing heard yet"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("display never came up:\n%s", screen.text())
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("interrupted run returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still running after being interrupted")
	}
}

func TestBadUsage(t *testing.T) {
	for _, args := range [][]string{
		{"-no-such-flag"},
		{"stray"},
		{"-iq-file", "a", "-audio-file", "b"},
		{"-format", "xml"},
		{"-gain", "loud"},
		{"-audio-layout", "abc"},
		{"-daemon"},
		{"-daemon", "-listen", ":0", "-format", "tui"},
		{"-location", "somewhere"},
		{"-location", "95,10"},
		{"-max-age", "0s"},
	} {
		stdout, stderr, err := readais(t, nil, args...)
		if err == nil {
			t.Errorf("%v: accepted", args)
		}
		if stdout != "" || !strings.Contains(stderr, "Usage: readais") {
			t.Errorf("%v: stdout %q, stderr %q", args, stdout, stderr)
		}
	}
}

func TestRuntimeErrors(t *testing.T) {
	for _, args := range [][]string{
		{"-iq-file", "/no/such/file"},
		{"-audio-file", "/no/such/file"},
		{"-iq-file", "/dev/null", "-sample-rate", "1000000"},
		{"-iq-file", "/dev/null", "-listen", "256.0.0.1:1"},
	} {
		_, stderr, err := readais(t, nil, args...)
		if err == nil {
			t.Errorf("%v: no error", args)
		}
		if strings.Contains(stderr, "Usage:") {
			t.Errorf("%v: printed usage for a runtime failure", args)
		}
	}
}

func TestVersion(t *testing.T) {
	stdout, _, err := readais(t, nil, "-version")
	if err != nil || stdout != "readais "+version+"\n" {
		t.Errorf("got %q, %v", stdout, err)
	}
	// `make bump` rewrites the constant and tags the commit to match, so
	// it has to stay a plain three-part version.
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(version) {
		t.Errorf("version %q is not of the form 1.2.3", version)
	}

	// A build from a release's tag reports just the version; any other
	// says what it was built from.
	defer func(old string) { build = old }(build)
	build = "v" + version
	if got := versionString(); got != version {
		t.Errorf("at the tag: got %q", got)
	}
	build = "v" + version + "-3-gabc1234-dirty"
	if got := versionString(); got != version+" (build v"+version+"-3-gabc1234-dirty)" {
		t.Errorf("past the tag: got %q", got)
	}
}

// phase is the angle of v in radians.
func phase(v complex64) float64 {
	return math.Atan2(float64(imag(v)), float64(real(v)))
}
