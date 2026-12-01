package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/mik3y/readais/internal/decode"
	"github.com/mik3y/readais/internal/demod"
	"github.com/mik3y/readais/internal/nmea"
	"github.com/mik3y/readais/internal/output"
	"github.com/mik3y/readais/internal/source"
)

// statusInterval is how often a line of statistics is logged.
const statusInterval = time.Minute

// run is the whole program, with its surroundings passed in so that tests
// can drive it. It returns when the input ends or ctx is cancelled.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cfg, err := parseFlags(args, stderr)
	if errors.Is(err, errVersion) {
		fmt.Fprintln(stdout, "readais", version)
		return nil
	}
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stderr, "readais: %v\n\n%s", err, usage)
		}
		return flag.ErrHelp
	}
	logf := func(format string, a ...any) {
		if !cfg.quiet {
			fmt.Fprintf(stderr, "readais: "+format+"\n", a...)
		}
	}

	// Open the outputs before the input, so that a bad address is reported
	// without first claiming the radio.
	sink := &sink{nmeaHub: output.NewHub(), jsonHub: output.NewHub(), decoder: decode.NewDecoder()}
	if !cfg.daemon {
		sink.stdout = bufio.NewWriter(stdout)
		sink.stdoutJSON = cfg.format == "json"
	}
	var listeners []net.Listener
	defer func() {
		// Stop accepting, then let connected clients have what is queued.
		for _, ln := range listeners {
			ln.Close()
		}
		sink.nmeaHub.Close()
		sink.jsonHub.Close()
	}()
	serve := func(specs []string, hub *output.Hub, what string) error {
		for _, spec := range specs {
			ln, err := output.Listen(spec)
			if err != nil {
				return fmt.Errorf("cannot listen on %s: %w", spec, err)
			}
			listeners = append(listeners, ln)
			logf("serving %s on %s", what, ln.Addr())
			go hub.Serve(ln)
		}
		return nil
	}
	if err := serve(cfg.listen, sink.nmeaHub, "AIVDM sentences"); err != nil {
		return err
	}
	if err := serve(cfg.listenJSON, sink.jsonHub, "JSON messages"); err != nil {
		return err
	}

	in, err := openInput(cfg, stdin)
	if err != nil {
		return err
	}
	logf("receiving from %s", in.name)

	// Reads from a file, pipe or network connection can block for ever, so
	// closing the input is what interrupts them. A radio always returns
	// promptly, and librtlsdr must not be closed while a read is under way;
	// there the loop notices the cancellation by itself.
	var closeOnce sync.Once
	closeInput := func() { closeOnce.Do(func() { in.closer.Close() }) }
	defer closeInput()
	if !in.device {
		stop := context.AfterFunc(ctx, closeInput)
		defer stop()
	}

	if !in.live {
		// A recording is decoded as fast as it can be read. Receive times
		// would say nothing about the messages, so pin them to the start.
		start := time.Now()
		sink.now = func() time.Time { return start }
	}

	status := time.NewTicker(statusInterval)
	defer status.Stop()
	for {
		err := in.step(sink.frame)
		sink.flush()
		if ctx.Err() != nil {
			err = nil
			break
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("reading from %s: %w", in.name, err)
		}
		select {
		case <-status.C:
			logf("%d messages so far, %d clients connected",
				sink.count, sink.nmeaHub.Clients()+sink.jsonHub.Clients())
		default:
		}
	}
	logf("%d messages received", sink.count)
	return sink.err
}

// sink turns frames into output lines and hands them to stdout and the
// socket clients.
type sink struct {
	stdout     *bufio.Writer // nil in daemon mode
	stdoutJSON bool
	nmeaHub    *output.Hub
	jsonHub    *output.Hub

	encoder nmea.Encoder
	decoder *decode.Decoder
	now     func() time.Time // nil means time.Now

	count int
	err   error // first failure writing to stdout
}

func (s *sink) frame(channel byte, data []byte) {
	s.count++
	sentences := s.encoder.Encode(data, channel)

	var text []byte
	for _, sentence := range sentences {
		text = append(text, sentence...)
		// NMEA 0183 ends sentences with CR LF.
		text = append(text, '\r', '\n')
	}
	s.nmeaHub.Publish(text)

	wantJSON := s.stdout != nil && s.stdoutJSON
	if wantJSON || s.jsonHub.Clients() > 0 {
		rec := decode.Record{Channel: string(channel), NMEA: sentences, Message: s.decoder.Decode(data)}
		rec.Type, rec.MMSI = decode.Header(data)
		if s.now != nil {
			rec.Time = s.now().UTC()
		} else {
			rec.Time = time.Now().UTC()
		}
		line := append(decode.JSON(rec), '\n')
		s.jsonHub.Publish(line)
		if wantJSON {
			text = line
		}
	}
	if s.stdout != nil && s.err == nil {
		_, s.err = s.stdout.Write(text)
	}
}

// flush pushes out what was printed while handling one block of input.
func (s *sink) flush() {
	if s.stdout != nil && s.err == nil {
		s.err = s.stdout.Flush()
	}
}

// input is an opened sample source together with the demodulator that suits
// it.
type input struct {
	name   string
	closer io.Closer
	live   bool // samples arrive in real time
	device bool // a local RTL-SDR
	// step reads and decodes one block, calling onFrame for each message.
	step func(onFrame func(channel byte, data []byte)) error
}

func openInput(cfg *config, stdin io.Reader) (*input, error) {
	if cfg.audioFile != "" {
		return openAudio(cfg, stdin)
	}

	in := &input{}
	var r io.ReadCloser
	var err error
	switch {
	case cfg.iqFile == "-":
		in.name, r = "standard input", stdinCloser(stdin)
	case cfg.iqFile != "":
		in.name = cfg.iqFile
		r, err = source.OpenIQFile(cfg.iqFile)
	case cfg.rtlTCP != "":
		in.name, in.live = "rtl_tcp at "+cfg.rtlTCP, true
		r, err = source.DialRTLTCP(cfg.rtlTCP, cfg.tuner)
	default:
		in.name, in.live, in.device = fmt.Sprintf("RTL-SDR device %d", cfg.device), true, true
		r, err = source.OpenRTLSDR(cfg.device, cfg.tuner)
	}
	if err != nil {
		return nil, err
	}
	rx, err := demod.NewReceiver(cfg.tuner.SampleRate)
	if err != nil {
		r.Close()
		return nil, err
	}
	in.closer = r

	// About a sixth of a second of samples per block at the default rate.
	buf := make([]byte, 1<<18)
	held := 0 // 1 when the last read ended halfway through an I/Q pair
	in.step = func(onFrame func(byte, []byte)) error {
		rx.OnFrame = onFrame
		n, err := r.Read(buf[held:])
		n += held
		rx.ProcessU8(buf[:n&^1])
		if held = n & 1; held == 1 {
			buf[0] = buf[n-1]
		}
		return err
	}
	return in, nil
}

func openAudio(cfg *config, stdin io.Reader) (*input, error) {
	in := &input{name: cfg.audioFile}
	var r io.Reader = stdin
	if cfg.audioFile == "-" {
		in.name, in.closer = "standard input", stdinCloser(stdin)
	} else {
		f, err := os.Open(cfg.audioFile)
		if err != nil {
			return nil, err
		}
		r, in.closer = f, f
	}

	// A WAV file announces itself in its first four bytes.
	br := bufio.NewReader(r)
	magic, _ := br.Peek(4)
	var audio *source.AudioReader
	var err error
	if string(magic) == "RIFF" {
		audio, err = source.NewWAVReader(br)
	} else {
		format := source.RawAudio
		format.Channels = len(cfg.audioLayout)
		audio, err = source.NewRawAudioReader(br, format)
	}
	if err == nil && audio.Format.Rate != demod.AudioRate {
		err = fmt.Errorf("audio is at %d Hz; it must be %d Hz", audio.Format.Rate, demod.AudioRate)
	}
	if err != nil {
		in.closer.Close()
		return nil, fmt.Errorf("%s: %w", in.name, err)
	}

	// Mono audio is labelled as the layout says. Stereo always carries
	// channel A on the left and B on the right.
	names := []byte{'A', 'B'}
	if audio.Format.Channels == 1 && cfg.audioLayout == "b" {
		names = []byte{'B'}
	}
	var onFrame func(byte, []byte)
	decoders := make([]*demod.Channel, audio.Format.Channels)
	for i := range decoders {
		name := names[i]
		decoders[i] = demod.NewChannel()
		decoders[i].OnFrame = func(data []byte) { onFrame(name, data) }
	}
	var block [][]float32
	in.step = func(f func(byte, []byte)) error {
		onFrame = f
		var err error
		block, err = audio.Read(8192, block)
		if err != nil {
			return err
		}
		for i, samples := range block {
			decoders[i].Process(samples)
		}
		return nil
	}
	return in, nil
}

// stdinCloser makes standard input closable, which is how a read that is
// waiting on a pipe gets interrupted.
func stdinCloser(stdin io.Reader) io.ReadCloser {
	if rc, ok := stdin.(io.ReadCloser); ok {
		return rc
	}
	return io.NopCloser(stdin)
}
