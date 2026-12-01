// Command readais receives AIS messages with a software defined radio and
// writes them out as NMEA AIVDM sentences or as decoded JSON.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/mik3y/readais/internal/demod"
	"github.com/mik3y/readais/internal/source"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "readais:", err)
		os.Exit(1)
	}
}

// config is everything the command line can set.
type config struct {
	// Input. At most one of rtlTCP, iqFile and audioFile is set; with none
	// the RTL-SDR device is used.
	device      int
	rtlTCP      string
	iqFile      string
	audioFile   string
	audioLayout string
	tuner       source.TunerConfig

	// Output.
	format     string
	daemon     bool
	listen     []string
	listenJSON []string
	quiet      bool
}

// listFlag collects a flag that may be given more than once.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

const usage = `Usage: readais [options]

readais receives AIS messages with an RTL-SDR and prints them to standard
output, one per line. It can also serve them to clients over TCP or Unix
sockets.

Input (default: the first RTL-SDR device):
  -device N            use RTL-SDR device number N (default 0)
  -rtl-tcp HOST:PORT   use the tuner behind an rtl_tcp server
  -iq-file FILE        read raw 8-bit IQ, as recorded by rtl_sdr ("-" for stdin)
  -audio-file FILE     read FM discriminator audio at 48 kHz: a WAV file, or
                       raw signed 16-bit as produced by rtl_fm ("-" for stdin)
  -audio-layout L      which AIS channel the audio holds: "a" or "b" for mono,
                       "ab" for stereo with one channel per side (default "a")

Tuner (RTL-SDR and rtl_tcp):
  -gain DB             tuner gain in dB, or "auto" (default "auto")
  -ppm N               frequency correction in parts per million (default 0)
  -sample-rate HZ      IQ sample rate; also describes -iq-file (default 1536000)

Output:
  -format FORMAT       what to print: "nmea" for AIVDM sentences or "json"
                       for decoded messages, one object per line (default "nmea")
  -listen ADDR         serve AIVDM sentences to clients connecting to ADDR
  -listen-json ADDR    serve decoded JSON messages to clients connecting to ADDR
  -daemon              print nothing to standard output; serve sockets only
  -quiet               do not report status on standard error

ADDR is HOST:PORT or :PORT for TCP, or a path such as /run/readais.sock for a
Unix socket. -listen and -listen-json may be repeated.

  -version             print the version and exit
`

func parseFlags(args []string, stderr io.Writer) (*config, error) {
	cfg := &config{}
	var gain string
	var showVersion bool

	fs := flag.NewFlagSet("readais", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	fs.IntVar(&cfg.device, "device", 0, "")
	fs.StringVar(&cfg.rtlTCP, "rtl-tcp", "", "")
	fs.StringVar(&cfg.iqFile, "iq-file", "", "")
	fs.StringVar(&cfg.audioFile, "audio-file", "", "")
	fs.StringVar(&cfg.audioLayout, "audio-layout", "a", "")
	fs.StringVar(&gain, "gain", "auto", "")
	fs.IntVar(&cfg.tuner.PPM, "ppm", 0, "")
	fs.IntVar(&cfg.tuner.SampleRate, "sample-rate", demod.DefaultSampleRate, "")
	fs.StringVar(&cfg.format, "format", "nmea", "")
	fs.Var((*listFlag)(&cfg.listen), "listen", "")
	fs.Var((*listFlag)(&cfg.listenJSON), "listen-json", "")
	fs.BoolVar(&cfg.daemon, "daemon", false, "")
	fs.BoolVar(&cfg.quiet, "quiet", false, "")
	fs.BoolVar(&showVersion, "version", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, err
		}
		// The flag package has already printed the problem.
		return nil, flag.ErrHelp
	}
	if showVersion {
		return nil, errVersion
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	inputs := 0
	for _, v := range []string{cfg.rtlTCP, cfg.iqFile, cfg.audioFile} {
		if v != "" {
			inputs++
		}
	}
	if inputs > 1 {
		return nil, errors.New("choose only one of -rtl-tcp, -iq-file and -audio-file")
	}
	switch cfg.audioLayout {
	case "a", "b", "ab":
	default:
		return nil, fmt.Errorf(`-audio-layout must be "a", "b" or "ab", not %q`, cfg.audioLayout)
	}

	cfg.tuner.Frequency = demod.CenterFreq
	if gain == "auto" {
		cfg.tuner.AutoGain = true
	} else {
		g, err := strconv.ParseFloat(gain, 64)
		if err != nil || g < 0 {
			return nil, fmt.Errorf(`-gain must be a number of dB or "auto", not %q`, gain)
		}
		cfg.tuner.Gain = g
	}

	if cfg.format != "nmea" && cfg.format != "json" {
		return nil, fmt.Errorf(`-format must be "nmea" or "json", not %q`, cfg.format)
	}
	if cfg.daemon && len(cfg.listen)+len(cfg.listenJSON) == 0 {
		return nil, errors.New("-daemon needs somewhere to send messages: add -listen or -listen-json")
	}
	return cfg, nil
}

var errVersion = errors.New("version requested")
