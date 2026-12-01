package demod

import (
	"fmt"
	"math"

	"github.com/mik3y/readais/internal/dsp"
)

const (
	// CenterFreq is where the tuner should sit: midway between the two AIS
	// channels, so that one tuner hears both.
	CenterFreq = 162_000_000
	// ChannelOffset is the distance from CenterFreq to each channel:
	// A (AIS 1, 87B) is at 161.975 MHz and B (AIS 2, 88B) at 162.025 MHz.
	ChannelOffset = 25_000
	// DefaultSampleRate is the IQ rate asked of the tuner by default.
	DefaultSampleRate = 1_536_000
)

// Frame is one received message and what is known about its signal.
type Frame struct {
	Channel byte // 'A' or 'B'
	Data    []byte
	// Repaired says the message failed its checksum as received and was
	// recovered by correcting one decision. See Channel.SetRepair.
	Repaired bool
	// Signal describes the transmission. It is nil for the first quarter
	// of a second of a stream, before the noise level is known.
	Signal *Signal
}

// Signal describes the radio signal a message arrived on.
type Signal struct {
	// Level is the power of the transmission in dB relative to the
	// strongest signal the tuner can represent (dBFS), so always negative.
	Level float64
	// Noise is the power in the channel when nobody is transmitting, in
	// the same units. Level minus Noise is the signal-to-noise ratio.
	Noise float64
	// FreqError is how far from the channel's frequency the transmission
	// appeared, in Hz, before any correction. It is the tuner's error
	// plus the transmitter's.
	FreqError float64
}

// SNR returns the signal-to-noise ratio in dB.
func (s *Signal) SNR() float64 { return s.Level - s.Noise }

// Receiver decodes both AIS channels from IQ samples centred on CenterFreq.
//
// Each channel is shifted to baseband and decimated to AudioRate, corrected
// for the tuner's frequency error, filtered to the channel width,
// FM-demodulated and handed to a Channel.
type Receiver struct {
	// OnFrame receives each valid frame. Its Data is only valid during
	// the call.
	OnFrame func(Frame)

	// AFC enables automatic frequency correction: the tuner's error is
	// measured from the signals themselves and removed. It is on by
	// default.
	AFC bool

	rate     int
	flushing bool
	iq       []complex64
	chans    [2]*iqChannel
	tuner    tunerTracker
}

type iqChannel struct {
	decim   *dsp.Decimator
	freq    *freqEstimator
	correct dsp.Rotator
	narrow  *dsp.Decimator
	disc    dsp.Discriminator
	dec     *Channel

	wide, tuned, base []complex64
	audio             []float32
	// power holds the instantaneous power of recent samples of base,
	// indexed like Channel's sample numbers, for measuring a frame's
	// level after it has been decoded.
	power [historySize]float32
	n     int
	floor noiseFloor
	// shift is the frequency correction being applied, in Hz.
	shift float64

	// held is the stretch of signal that has been measured but not yet
	// corrected and decoded; see afcDelay.
	held []complex64
}

// NewReceiver returns a receiver for IQ at sampleRate, which must be a
// multiple of AudioRate.
func NewReceiver(sampleRate int) (*Receiver, error) {
	if sampleRate < 4*AudioRate || sampleRate%AudioRate != 0 {
		return nil, fmt.Errorf("sample rate %d must be a multiple of %d and at least %d",
			sampleRate, AudioRate, 4*AudioRate)
	}
	decim := sampleRate / AudioRate
	fs := float64(sampleRate)

	// Stage 1 only has to stop aliasing, and is left wide so that a signal
	// several kHz off frequency still passes whole. After decimation
	// anything further than 40 kHz from the channel centre would fold
	// onto the wanted part; that also removes the other AIS channel,
	// 50 kHz away.
	n1 := int(3.3*fs/32000) | 1
	stage1 := dsp.LowPass(n1, 24000/fs)
	// Stage 2 sets the bandwidth seen by the discriminator, and is a
	// compromise. A discriminator falls apart once noise rivals the
	// signal, so the less noise let in the better: narrowing this from
	// 8.5 to 7 kHz gained about 15% more of the weakest messages. But it
	// must still pass a signal that is off frequency, by the transmitter's
	// error and by whatever tuner error has not been corrected; narrower
	// than this, strong signals a few kHz off start to be lost.
	stage2 := dsp.LowPass(31, 7000.0/AudioRate)

	r := &Receiver{AFC: true, rate: sampleRate}
	for i, name := range []byte{'A', 'B'} {
		offset := float64(ChannelOffset) / fs
		if name == 'A' {
			offset = -offset
		}
		c := &iqChannel{
			decim:  dsp.NewDecimator(stage1, offset, decim),
			freq:   newFreqEstimator(),
			narrow: dsp.NewDecimator(stage2, 0, 1),
			dec:    NewChannel(),
			// The delay line starts out full of silence.
			held: make([]complex64, afcDelay, 2*afcDelay),
		}
		c.freq.onEstimate = r.tuner.add
		c.dec.OnFrame = func(data []byte, at Span) {
			signal := c.measure(at)
			if signal != nil && signal.SNR() < minSNR(at.Repaired) {
				// Nothing was being transmitted: the decoders made this
				// out of noise.
				return
			}
			if r.OnFrame != nil {
				r.OnFrame(Frame{Channel: name, Data: data, Repaired: at.Repaired, Signal: signal})
			}
		}
		r.chans[i] = c
	}
	return r, nil
}

// ProcessU8 consumes interleaved unsigned 8-bit I/Q pairs, the native format
// of RTL-SDR tuners. len(buf) must be even.
func (r *Receiver) ProcessU8(buf []byte) {
	iq := r.iq[:0]
	for i := 0; i+1 < len(buf); i += 2 {
		iq = append(iq, complex(u8ToFloat[buf[i]], u8ToFloat[buf[i+1]]))
	}
	r.iq = iq
	r.Process(iq)
}

// Process consumes complex baseband samples.
func (r *Receiver) Process(iq []complex64) {
	for _, c := range r.chans {
		c.wide = c.decim.Process(iq, c.wide[:0])
		tuned := c.wide
		if r.AFC {
			tuned = r.correct(c)
		}
		c.base = c.narrow.Process(tuned, c.base[:0])
		// In pieces shorter than the power history, so that it still
		// covers a frame when the decoder reports it.
		for base := c.base; len(base) > 0; {
			piece := base[:min(len(base), noiseBlock)]
			base = base[len(piece):]
			var sum float32
			for _, x := range piece {
				p := real(x)*real(x) + imag(x)*imag(x)
				c.power[c.n%historySize] = p
				c.n++
				sum += p
			}
			// The silence padding the start and end of the stream is
			// not noise; keep it, and the samples the filters smear
			// it into, out of the estimate.
			if c.n-len(piece) >= afcDelay+2*postFilterTaps && !r.flushing {
				c.floor.add(float64(sum), len(piece))
			}
			c.audio = c.disc.Process(piece, c.audio[:0])
			c.dec.Process(c.audio)
		}
	}
}

// measure describes the signal of a frame from where it was in the stream.
func (c *iqChannel) measure(at Span) *Signal {
	// The decoder's low-pass filter delays what it sees by half its
	// length relative to the samples whose power was recorded.
	const filterDelay = postFilterTaps / 2
	start, end := max(at.Start-filterDelay, c.n-historySize, 0), at.End-filterDelay
	noise := c.floor.level()
	if end <= start || noise == 0 {
		return nil // too early in the stream to have a noise level
	}
	var sum float64
	for i := start; i < end; i++ {
		sum += float64(c.power[i%historySize])
	}
	return &Signal{
		Level: decibels(sum / float64(end-start)),
		Noise: decibels(noise),
		// The discriminator reads radians per sample.
		FreqError: float64(at.Level)*AudioRate/(2*math.Pi) + c.shift,
	}
}

// minSNR is the weakest signal, in dB over the noise, that a frame is
// accepted from.
//
// A frame can only be decoded from a signal several dB stronger than the
// noise; nothing real arrives with less. But the decoders work on noise all
// the time, and now and then noise passes every other test, especially
// with error correction making several attempts at each failure. Measuring
// that there was no signal there at all is the one test noise cannot pass.
// A real capture of an empty channel produced such a frame within two
// minutes, at 1.3 dB.
func minSNR(repaired bool) float64 {
	if repaired {
		return 5
	}
	return 3
}

func decibels(power float64) float64 {
	return 10 * math.Log10(math.Max(power, 1e-12))
}

// noiseFloor estimates the power in a channel when nobody is transmitting.
//
// AIS channels are idle most of the time, so the quietest stretch seen
// recently is a fair measure of the noise. The minimum is taken over two
// alternating periods, which lets the estimate rise again if the noise
// does.
type noiseFloor struct {
	sum     float64
	n       int
	seen    int // blocks measured in total, up to noiseMinBlocks
	blocks  int
	current float64 // quietest block of the period under way
	last    float64 // quietest block of the period before
}

const (
	noiseBlock  = AudioRate / 100 // 10 ms: shorter than a transmission
	noisePeriod = 300             // blocks per period: 3 s
	// noiseMinBlocks is how many blocks must have been measured before
	// the quietest of them is taken for the noise level: more than the
	// longest transmission, so that they cannot all lie inside one.
	noiseMinBlocks = 15
)

func (f *noiseFloor) add(sum float64, n int) {
	f.sum += sum
	f.n += n
	if f.n < noiseBlock {
		return
	}
	mean := f.sum / float64(f.n)
	f.sum, f.n = 0, 0
	f.seen = min(f.seen+1, noiseMinBlocks)
	if f.blocks == 0 || mean < f.current {
		f.current = mean
	}
	if f.blocks++; f.blocks == noisePeriod {
		f.last, f.current, f.blocks = f.current, 0, 0
	}
}

// level returns the noise power, or 0 if it is not known yet.
func (f *noiseFloor) level() float64 {
	switch {
	case f.seen < noiseMinBlocks:
		return 0
	case f.blocks == 0:
		return f.last
	case f.last == 0:
		return f.current
	}
	return math.Min(f.current, f.last)
}

// Flush pushes through whatever the receiver is still holding, by feeding
// it a moment of silence. Call it when the input ends, or the last message
// of a recording can be left undecoded inside the filters.
func (r *Receiver) Flush() {
	silence := make([]complex64, r.rate/AudioRate*(2*afcDelay+AudioRate/20))
	r.flushing = true
	r.Process(silence)
	r.flushing = false
}

// correct measures the frequency error in c.wide and returns earlier
// signal with the error removed.
//
// Measuring runs ahead of correcting by afcDelay samples. The error is
// found from the start of a transmission, and the delay means it is known
// by the time that same transmission is corrected, so even the first one
// heard can be decoded. The work is done in fixed steps, counted from the
// start of the stream, so that the result does not depend on how the input
// happened to be divided between calls.
func (r *Receiver) correct(c *iqChannel) []complex64 {
	c.held = append(c.held, c.wide...)
	c.tuned = c.tuned[:0]
	done := 0
	for len(c.held)-done >= afcDelay+afcHop {
		c.freq.process(c.held[done+afcDelay : done+afcDelay+afcHop])
		c.shift = r.tuner.offset
		c.correct.SetShift(-c.shift / AudioRate)
		c.tuned = c.correct.Process(c.held[done:done+afcHop], c.tuned)
		done += afcHop
	}
	c.held = c.held[:copy(c.held, c.held[done:])]
	return c.tuned
}

// SetRepair turns error correction on or off; see Channel.SetRepair.
func (r *Receiver) SetRepair(on bool) {
	for _, c := range r.chans {
		c.dec.SetRepair(on)
	}
}

// Noise returns the noise level on each channel in dBFS: the power
// present when nobody is transmitting.
func (r *Receiver) Noise() (a, b float64) {
	return decibels(r.chans[0].floor.level()), decibels(r.chans[1].floor.level())
}

// FrequencyError returns the tuner's measured frequency error in Hz, which
// is being corrected for. ok is false until enough signals have been heard
// to measure it, or if AFC is off.
func (r *Receiver) FrequencyError() (hz float64, ok bool) {
	return r.tuner.offset, r.AFC && r.tuner.locked
}

var u8ToFloat = func() (t [256]float32) {
	for i := range t {
		t[i] = (float32(i) - 127.5) / 127.5
	}
	return
}()
