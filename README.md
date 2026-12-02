# `readais` - a program for reading AIS data

[![Latest release](https://img.shields.io/github/v/release/mik3y/readais)](https://github.com/mik3y/readais/releases/latest)
[![Tests](https://img.shields.io/github/actions/workflow/status/mik3y/readais/ci.yml?branch=main&label=tests)](https://github.com/mik3y/readais/actions/workflows/ci.yml)
[![Go version](https://img.shields.io/github/go-mod/go-version/mik3y/readais)](go.mod)
[![License](https://img.shields.io/github/license/mik3y/readais)](LICENSE.txt)

`readais` is a program that decodes AIS data from Software Defined Radio (SDR) sources and outputs AIVDM messages.

It is an alternative to the venerable `rtl_ais`, and a spiritual peer to programs like `readsb`.

<img width="962" height="574" alt="image" src="https://github.com/user-attachments/assets/458fc41e-3e97-4ea3-92a0-652518e0da66" />

## Design goals

I started this project with a few design goals.

* **Modern and portable.** I wanted a modern and portable program I could run on Linux devices like Raspberry Pi and Mac OS X.
* **Written in Go.** Mostly out of personal preference but also to take advantage of its rich package ecosystem, I wanted to write something in Go.
* **Built for modern applications.** I want to feed AIS data somewhere, and so I wanted a base protocol reader/decoder written with on-device modularity in mind. The protocol buffer based systems found in the ADS-B world were an inspiration.
* **Good tests.** I am learning, especially about the AIS protocol, so good tests and unittests are important to aid in that understanding.

## Overall design

`readais` operates either in the foreground (default), or as a daemon which can be connected to over a local or TCP socket.

The program listens to a configurable input device, and streams AIVDM messages through `stdout` (foreground mode only) and over the socket. Messages are also available fully decoded, as JSON.

`readais` is a receiver only. It does not feed aggregators itself; feeders connect to its sockets, or read its output, downstream.

## Building

You need Go 1.26 or newer, a C compiler, `pkg-config` and `librtlsdr`:

```
brew install librtlsdr pkg-config          # macOS
sudo apt install librtlsdr-dev pkg-config  # Debian, Ubuntu, Raspberry Pi OS
```

Then:

```
make build        # or: go build -o readais ./cmd/readais
```

`sudo make install` then copies the binary to `/usr/local/bin`.

To build without `librtlsdr`, for example to decode recordings or to use a tuner on another machine through `rtl_tcp`, run `make build-pure`. That binary needs no C compiler and cross-compiles easily, but cannot open an RTL-SDR directly.

## Usage

With an RTL-SDR plugged in, run it with no arguments:

```
readais
```

The tuner is set midway between the two AIS channels (161.975 and 162.025 MHz) and both are decoded at once.

### The vessel table

In a terminal, `readais` shows a live table of the vessels it can hear:

```
 readais 0.1 │ RTL-SDR device 0 │ 3 vessels │ 1,204 msgs · 38/min │ A 611 · B 593 │ noise -46/-47 dBFS │ tuner +1.0 ppm
┏━━━━━━━━━━━┳━━━━━━━━━━━━━━┳━━━━━━━━━┳━━━━━━━━━━━┳━━━━━━━━━━━━━━━━━━━━━━┳━━━━━━━━━━━━┳━━━━━━━━━┳━━━━━━━━┳━━━━━━━━┳━━━━━━━┓
┃ MMSI      ┃ Name         ┃ Type    ┃ Status    ┃ Position             ┃      Range ┃   Speed ┃ Course ┃ Signal ┃  Seen ┃
┡━━━━━━━━━━━╇━━━━━━━━━━━━━━╇━━━━━━━━━╇━━━━━━━━━━━╇━━━━━━━━━━━━━━━━━━━━━━╇━━━━━━━━━━━━╇━━━━━━━━━╇━━━━━━━━╇━━━━━━━━╇━━━━━━━┩
│ 366000001 │ EVER FORWARD │ Cargo   │ Under way │ 37.9000°N 122.5000°W │  7.7 nm NW │ 12.3 kn │ 204° ↙ │  18 dB │    0s │
├───────────┼──────────────┼─────────┼───────────┼──────────────────────┼────────────┼─────────┼────────┼────────┼───────┤
│ 993692001 │ SF BUOY      │ Nav aid │           │ 37.7500°N 122.6900°W │ 14.1 nm W  │         │        │  13 dB │ 1m30s │
└───────────┴──────────────┴─────────┴───────────┴──────────────────────┴────────────┴─────────┴────────┴────────┴───────┘
┌──────────────────────────────────────────────────── Log ────────────────────────────────────────────────────┐
│ 12:00:07 !AIVDM,1,1,,A,15MwlV0P00GRUEdCD@0p4OvT0<11,0*71                                                    │
└─────────────────────────────────────────────────────────────────────────────────────────────────────────────┘
 ↑↓ select · ⏎ details · l log · b borders · s sort: range · q quit
```

A vessel's row builds up over time, because AIS spreads what it knows over several messages: position and speed arrive every few seconds, the name, type and destination only every six minutes. A row is bold for a moment each time its vessel is heard, and grey once it has been silent for seven minutes.

The header shows totals for the session and the state of the radio: the noise level on each channel, and the tuner's frequency error, which is measured from the signals and corrected automatically. The Signal column is how far each vessel's last message stood above the noise; around 10 dB is the least that decodes reliably. Watching these while adjusting `-gain` or moving the antenna shows what helps. If the header ever shows `lost` in red, samples arrived faster than they could be decoded and some were discarded, which means the machine is overloaded.

The log pane shows what `-format nmea` would have printed: each message's sentences, and status messages.

| Key | Action |
|---|---|
| `↑` `↓` `PgUp` `PgDn` | Move the selection. It stays on the same vessel as rows reorder. |
| `Enter` or `d` | Show or hide everything known about the selected vessel. On a wide terminal it sits beside the log; on a narrow one it takes the log's place. |
| `l` | Show or hide the log. |
| `b` | Turn the table's lines off, which fits twice as many vessels on screen, or back on. |
| `s` | Change the sort order: name, last heard, messages, range. |
| `Ctrl-L` | Redraw the screen. |
| `q` or `Ctrl-C` | Quit. |

Give your own position with `-location LAT,LON` (decimal degrees, for example `-location 37.81,-122.36`) to get the Range column, with the distance and compass direction to each vessel, and to sort by it. Vessels are dropped after ten minutes of silence; change that with `-max-age`. On a narrow terminal the less important columns are hidden.

### Plain output

When standard output is not a terminal, for example when piped to another program, `readais` prints one AIVDM sentence per line instead. Ask for that in a terminal with `-format nmea`:

```
$ readais -format nmea
readais: receiving from RTL-SDR device 0
!AIVDM,1,1,,A,15MwlV0P00GRUEdCD@0p4OvT0<11,0*71
!AIVDM,1,1,,B,34`ecn1000GRol0CCkk<DofR0000,0*2E
```

Status goes to standard error, so standard output can be piped elsewhere.

Common options:

| Option | Meaning |
|---|---|
| `-gain 40.2` | Tuner gain in dB. The default is `auto`. |
| `-ppm 3` | Correct for the tuner's crystal error, in parts per million. Rarely needed: up to about 50 ppm is measured and corrected automatically (`-no-afc` turns that off). |
| `-device 1` | Use the second RTL-SDR. |
| `-format nmea` | Print AIVDM sentences instead of showing the table. |
| `-format json` | Print decoded messages, one JSON object per line. |
| `-listen :10110` | Also serve sentences to any client connecting to TCP port 10110. |
| `-listen /run/readais.sock` | The same, on a Unix socket. |
| `-listen-json :10111` | Serve decoded JSON messages. |
| `-daemon` | No table and nothing on standard output; serve sockets only. |

`-listen` and `-listen-json` can each be given several times. `readais -help` lists everything.

A typical daemon, with a quick check that it is working:

```
readais -daemon -listen :10110 -listen-json /tmp/readais.sock &
nc localhost 10110
```

`-daemon` does not detach from the terminal; run it under systemd or similar. A client that stops reading is disconnected once about a thousand messages are waiting for it.

### Running as a service

`contrib/readais.service` is a systemd unit that runs the daemon above as an unprivileged user and restarts it if it fails:

```
make build
sudo make install
sudo install -m 644 contrib/readais.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now readais
journalctl -u readais -f
```

Edit the `ExecStart` line in the unit to change ports or add options such as `-gain`. If the service cannot open the dongle, install the `rtl-sdr` package, whose udev rules give the `plugdev` group access to it, and replug.

### JSON output

Each line is one message:

```json
{"time":"2026-12-01T21:15:58.397149763Z","channel":"A","type":1,"mmsi":366998680,"nmea":["!AIVDM,1,1,,A,15MwlV0P00GRUEdCD@0p4OvT0<11,0*71"],"signal":{"level":-32.4,"noise":-46.1,"snr":13.7,"freq_error":212},"message":{"MessageID":1,"UserID":366998680,"NavigationalStatus":0,"Sog":0,"Longitude":-118.27425666666666,"Latitude":33.75787166666667,"Cog":206.5,"TrueHeading":511,"Timestamp":18}}
```

(Some fields of `message` are left out above.)

| Field | Meaning |
|---|---|
| `time` | When the message was received. For a recording, when decoding started. |
| `channel` | `A` (161.975 MHz) or `B` (162.025 MHz). |
| `type`, `mmsi` | The AIS message type and the sender. |
| `nmea` | The same message as AIVDM sentences. |
| `repaired` | Present and `true` when the message failed its checksum as received and was recovered by correcting one doubtful bit. See *How it works*. |
| `signal.level` | Power of the transmission in dBFS: decibels below the strongest signal the tuner can represent. |
| `signal.noise` | Power in the channel between transmissions, in dBFS. |
| `signal.snr` | `level` minus `noise`, in dB. |
| `signal.freq_error` | How far off the channel frequency the transmission appeared, in Hz. Mostly the tuner's own error. |
| `message` | The decoded fields, which depend on the type. They are named as in [go-ais](https://github.com/BertoldVdb/go-ais), which does the decoding. |

`signal` is absent for audio inputs and for the first quarter of a second of a stream. `message` is absent when a message passed its checksum but could not be decoded.

### Other inputs

| Option | Input |
|---|---|
| `-rtl-tcp HOST:PORT` | A tuner on another machine, shared with `rtl_tcp`. |
| `-iq-file FILE` | Raw 8-bit IQ as recorded by `rtl_sdr`, centred on 162.000 MHz. Give its rate with `-sample-rate`. |
| `-audio-file FILE` | FM discriminator audio at 48 kHz: a WAV file, or raw 16-bit samples as produced by `rtl_fm`. `-audio-layout` says which AIS channel it holds (`a`, `b`, or `ab` for stereo). |

`-` reads from standard input. To see `readais` decode real signals without any hardware, fetch the sample recordings (see below) and run:

```
make recordings
readais -audio-file testdata/recordings/long-beach.x.wav -location 33.74,-118.2
readais -audio-file testdata/recordings/long-beach.x.wav -format json
```

`-sample-rate` must be a multiple of 48000 that the tuner supports; the default is 1536000.

## Running tests

Tasks are defined in the `Makefile`.

```
make test
```

This runs the unit tests and the end-to-end tests, which decode synthetic signals generated at test time. It needs no hardware and no network access.

```
make test-recordings
```

This downloads about 150 MB of real off-air recordings from [tpainter/pyAIS](https://github.com/tpainter/pyAIS) into `testdata/recordings/`, then decodes them and compares the message counts against baselines in `internal/demod/recordings_test.go`. The recordings are not part of this repository and the directory is ignored by git. Later runs reuse the downloaded files.

`make recordings` downloads the files without running anything. `make clean-recordings` deletes them.

Without `make`, the equivalent commands are `go test ./...` and `go test ./internal/demod -run TestRecordings -v`. The recording tests skip themselves when the files are absent.

## Releasing

```
make bump               # 1.0.1 -> 1.0.2
make bump PART=minor    # 1.0.1 -> 1.1.0
make bump PART=major    # 1.0.1 -> 2.0.0
make bump TO=1.4.0      # to exactly that version
```

This gives the "Current version (unreleased)" section of `CHANGELOG.md` the new version and today's date, starts a fresh unreleased section above it, writes the version to `cmd/readais/version.go` (the one place it is recorded), commits, and tags the commit `v1.0.2`. It refuses to run with uncommitted changes or with nothing listed in the changelog. Nothing is pushed; pushing the tag is what builds and publishes the release:

```
git push && git push origin v1.0.2
```

## How it works

Each stage is a small package under `internal/`, with tests that are meant to be readable as an introduction to that part of AIS.

| Package | Job |
|---|---|
| `source` | Gets samples from an RTL-SDR, `rtl_tcp`, or a file. |
| `dsp` | Filters, frequency shifting, decimation and the FM discriminator. |
| `demod` | Splits IQ into the two channels and recovers bits from each. |
| `hdlc` | Finds frames in the bit stream: flags, bit stuffing and the CRC. |
| `nmea` | Writes a frame as AIVDM sentences. |
| `decode` | Decodes a frame's fields, using go-ais. |
| `output` | Serves lines to socket clients. |
| `track` | Merges messages into a picture of each vessel. |
| `tui` | Draws the vessel table. |

The demodulator follows the simple approach of `rtl_ais`: an FM discriminator followed by a bit slicer. Instead of recovering the transmitter's clock, it decodes all five possible sampling phases at once, with four ways of setting the slicing threshold, and lets the CRC pick the winner. The most effective of the four measures the threshold from the preamble that opens every burst and holds it for the rest of the frame. Frames that pass the CRC must also be the right length for their message type, and must have arrived on a signal measurably stronger than the noise.

When a frame fails its CRC, the decoder looks at the few bit decisions it was least sure of and tries reversing each. If exactly one of those makes the frame valid, it is accepted. On signals at the edge of reception this recovers roughly a third more messages. The cost is a slightly higher chance of a wrong message getting through, since a 16-bit CRC passes one random pattern in 65,536 and repair makes a few tries per failed frame where there was one. JSON output marks such messages `"repaired": true`, and `-no-repair` turns the feature off.

A cheap tuner can be tens of parts per million off frequency, which would put signals partly outside the channel filter. The receiver measures that error from the signals themselves, before decoding them: squaring a GMSK signal turns it into two spectral lines 9600 Hz apart, centred on twice the carrier frequency. The error is then removed ahead of the channel filter.

## Decisions and future work

* **Output formats.** AIVDM sentences are the baseline because every downstream consumer understands them. JSON gives decoded messages. A protobuf output, as found in the ADS-B world, would add a typed schema and compact encoding, and is deferred until there is a consumer that wants it.
* **RTL-SDR access.** `readais` links `librtlsdr` directly with cgo, so that a single program does everything. Other SDRs could be added behind the same interface.
* **Reception quality.** More sophisticated demodulators, as in AIS-catcher, decode noticeably more messages than the discriminator approach used here. The sample recordings give a benchmark to improve against.
* **Packaging.** Pushing a `v*` tag builds release archives with GitHub Actions. Builds with RTL-SDR support link `librtlsdr` dynamically, so it must be installed where they run; there are no Debian packages or Docker images.

## License

MIT. See [LICENSE.txt](LICENSE.txt).
