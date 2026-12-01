package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"golang.org/x/term"

	"github.com/mik3y/readais/internal/decode"
	"github.com/mik3y/readais/internal/demod"
	"github.com/mik3y/readais/internal/nmea"
	"github.com/mik3y/readais/internal/output"
	"github.com/mik3y/readais/internal/source"
	"github.com/mik3y/readais/internal/track"
	"github.com/mik3y/readais/internal/tui"
)

// statusInterval is how often a line of statistics is logged.
const statusInterval = time.Minute

// run is the whole program, with its surroundings passed in so that tests
// can drive it. It returns when the input ends or ctx is cancelled.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cfg, err := parseFlags(args, stderr)
	if errors.Is(err, errVersion) {
		fmt.Fprintln(stdout, "readais", versionString())
		return nil
	}
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stderr, "readais: %v\n\n%s", err, usage)
		}
		return flag.ErrHelp
	}
	if cfg.format == "" {
		cfg.format = "nmea"
		if !cfg.daemon && isTerminal(stdout) {
			cfg.format = "tui"
		}
	}
	// Status goes to standard error, until the full-screen display takes
	// the terminal over and shows it instead.
	var display *tui.UI
	logf := func(format string, a ...any) {
		if display != nil {
			display.SetStatus(fmt.Sprintf(format, a...))
			display.Log(fmt.Sprintf(format, a...))
		} else if !cfg.quiet {
			fmt.Fprintf(stderr, "readais: "+format+"\n", a...)
		}
	}

	// Open the outputs before the input, so that a bad address is reported
	// without first claiming the radio.
	sink := &sink{nmeaHub: output.NewHub(), jsonHub: output.NewHub(), decoder: decode.NewDecoder()}
	switch {
	case cfg.format == "tui":
		sink.table = track.NewTable()
	case !cfg.daemon:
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

	// A read can block for ever, so closing the input is what interrupts
	// it when the program is told to stop.
	var closeOnce sync.Once
	closeInput := func() { closeOnce.Do(func() { in.closer.Close() }) }
	defer closeInput()
	stop := context.AfterFunc(ctx, closeInput)
	defer stop()

	if !in.live {
		// A recording is decoded as fast as it can be read. Receive times
		// would say nothing about the messages, so pin them to the start.
		start := time.Now()
		sink.now = func() time.Time { return start }
	}

	// receive decodes input until it ends or ctx is cancelled.
	receive := func(ctx context.Context) error {
		status := time.NewTicker(statusInterval)
		defer status.Stop()
		lost, lostReported := 0.0, time.Time{}
		for {
			// Say so when samples are being lost, but not more than once
			// every few seconds.
			if in.lost != nil && time.Since(lostReported) > 5*time.Second {
				if now := in.lost(); now > lost {
					logf("lost %.2f s of samples: decoding is not keeping up with the radio (%.2f s in total)", now-lost, now)
					lost, lostReported = now, time.Now()
				}
			}
			err := in.step(sink.frame)
			if err == io.EOF && in.flush != nil {
				in.flush()
			}
			sink.flush()
			if in.onStep != nil {
				in.onStep()
			}
			if ctx.Err() != nil || err == io.EOF {
				return nil
			}
			if err != nil {
				return fmt.Errorf("reading from %s: %w", in.name, err)
			}
			select {
			case <-status.C:
				if display == nil {
					logf("%d messages so far, %d clients connected",
						sink.count, sink.nmeaHub.Clients()+sink.jsonHub.Clients())
				}
			default:
			}
		}
	}

	if cfg.format != "tui" {
		if err := receive(ctx); err != nil {
			return err
		}
		logf("%d messages received", sink.count)
		return sink.err
	}

	// The display owns this goroutine and the receiver gets its own. Either
	// one finishing ends the other, except that a recording running out
	// leaves the display up for the results to be read.
	// The receiver runs on another goroutine, so the display reads a copy
	// of its state that is refreshed after every block of input.
	var radio func() tui.Radio
	if in.radio != nil {
		var mu sync.Mutex
		var latest tui.Radio
		in.onStep = func() {
			state := in.radio()
			mu.Lock()
			latest = state
			mu.Unlock()
		}
		radio = func() tui.Radio {
			mu.Lock()
			defer mu.Unlock()
			return latest
		}
	}
	maxAge := cfg.maxAge
	if !in.live {
		// A recording is over in moments. Keep what it held on screen.
		maxAge = 100 * 365 * 24 * time.Hour
	}
	display = tui.New(sink.table, tui.Options{
		Version: version,
		Source:  in.name,
		MaxAge:  maxAge,
		Home:    cfg.location,
		Screen:  testScreen,
		Clients: func() int { return sink.nmeaHub.Clients() + sink.jsonHub.Clients() },
		Radio:   radio,
	})
	// The log pane shows what plain mode would have printed.
	display.Log("receiving from " + in.name)
	sink.onSentences = func(sentences []string) { display.Log(sentences...) }
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	received := make(chan error, 1)
	go func() {
		err := receive(ctx)
		if err != nil {
			display.Stop()
		} else if ctx.Err() == nil {
			display.SetStatus("End of input. Press q to quit.")
			display.Log(fmt.Sprintf("end of input: %d messages received", sink.count))
		}
		received <- err
	}()
	uiErr := display.Run(ctx)
	cancel()
	closeInput() // interrupt a read that may never return by itself
	err = <-received
	display = nil // the terminal is back; report on standard error again
	if err != nil {
		return err
	}
	if uiErr != nil {
		return fmt.Errorf("cannot use the terminal: %w (try -format nmea)", uiErr)
	}
	logf("%d messages received", sink.count)
	return nil
}

// testScreen stands in for the terminal in tests.
var testScreen tcell.Screen

// isTerminal reports whether w is an interactive terminal.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// sink turns frames into output lines and hands them to stdout and the
// socket clients.
type sink struct {
	stdout     *bufio.Writer // nil when nothing is printed
	stdoutJSON bool
	nmeaHub    *output.Hub
	jsonHub    *output.Hub
	table      *track.Table // nil unless the vessel table is shown
	// onSentences, if set, receives each message's AIVDM sentences.
	onSentences func([]string)

	encoder nmea.Encoder
	decoder *decode.Decoder
	now     func() time.Time // nil means time.Now

	count int
	err   error // first failure writing to stdout
}

func (s *sink) frame(f demod.Frame) {
	channel, data := f.Channel, f.Data
	s.count++
	sentences := s.encoder.Encode(data, channel)

	var text []byte
	for _, sentence := range sentences {
		text = append(text, sentence...)
		// NMEA 0183 ends sentences with CR LF.
		text = append(text, '\r', '\n')
	}
	s.nmeaHub.Publish(text)
	if s.onSentences != nil {
		s.onSentences(sentences)
	}

	wantJSON := s.stdout != nil && s.stdoutJSON
	if wantJSON || s.table != nil || s.jsonHub.Clients() > 0 {
		rec := decode.Record{Channel: string(channel), NMEA: sentences, Repaired: f.Repaired, Message: s.decoder.Decode(data)}
		rec.Type, rec.MMSI = decode.Header(data)
		if s.now != nil {
			rec.Time = s.now().UTC()
		} else {
			rec.Time = time.Now().UTC()
		}
		if f.Signal != nil {
			rec.Signal = &decode.Signal{
				Level:     math.Round(f.Signal.Level*10) / 10,
				Noise:     math.Round(f.Signal.Noise*10) / 10,
				SNR:       math.Round(f.Signal.SNR()*10) / 10,
				FreqError: math.Round(f.Signal.FreqError),
			}
		}
		if s.table != nil {
			s.table.Update(rec.Time, channel, rec.Type, rec.MMSI, rec.Message, rec.Signal)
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
	// lost reports how many seconds of samples have been discarded
	// because they arrived faster than they were decoded. Optional.
	lost func() float64
	// step reads and decodes one block, calling onFrame for each message.
	step func(onFrame func(demod.Frame)) error
	// flush decodes whatever is still held back once the input has ended.
	// Optional.
	flush func()
	// radio reports the state of the receiver; nil for audio inputs, which
	// have none. It must be called from the goroutine that calls step.
	radio func() tui.Radio
	// onStep, if set, is called after every step.
	onStep func()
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
		in.name, in.live = fmt.Sprintf("RTL-SDR device %d", cfg.device), true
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
	if d, ok := r.(source.Dropper); ok {
		// Two bytes per sample.
		in.lost = func() float64 { return float64(d.Dropped()) / 2 / float64(cfg.tuner.SampleRate) }
	}
	rx.AFC = !cfg.noAFC
	rx.SetRepair(!cfg.noRepair)
	in.flush = rx.Flush
	in.radio = func() tui.Radio {
		var state tui.Radio
		state.TunerError, state.TunerKnown = rx.FrequencyError()
		state.NoiseA, state.NoiseB = rx.Noise()
		if in.lost != nil {
			state.Lost = in.lost()
		}
		return state
	}

	// About a sixth of a second of samples per block at the default rate.
	buf := make([]byte, 1<<18)
	held := 0 // 1 when the last read ended halfway through an I/Q pair
	in.step = func(onFrame func(demod.Frame)) error {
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
	var onFrame func(demod.Frame)
	decoders := make([]*demod.Channel, audio.Format.Channels)
	for i := range decoders {
		name := names[i]
		decoders[i] = demod.NewChannel()
		decoders[i].SetRepair(!cfg.noRepair)
		decoders[i].OnFrame = func(data []byte, at demod.Span) {
			onFrame(demod.Frame{Channel: name, Data: data, Repaired: at.Repaired})
		}
	}
	in.flush = func() {
		for _, d := range decoders {
			d.Flush()
		}
	}
	var block [][]float32
	in.step = func(f func(demod.Frame)) error {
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
