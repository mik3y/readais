package demod

import (
	"fmt"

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

// Receiver decodes both AIS channels from IQ samples centred on CenterFreq.
//
// Each channel is shifted to baseband and decimated to AudioRate, corrected
// for the tuner's frequency error, filtered to the channel width,
// FM-demodulated and handed to a Channel.
type Receiver struct {
	// OnFrame receives each valid frame and the channel ('A' or 'B') it
	// arrived on. The slice is only valid during the call.
	OnFrame func(channel byte, data []byte)

	// AFC enables automatic frequency correction: the tuner's error is
	// measured from the signals themselves and removed. It is on by
	// default.
	AFC bool

	rate  int
	iq    []complex64
	chans [2]*iqChannel
	tuner tunerTracker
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
	// Stage 2 sets the bandwidth seen by the discriminator. The signal is
	// about +-7 kHz wide; a little extra leaves room for the transmitter
	// being slightly off frequency.
	stage2 := dsp.LowPass(31, 8500.0/AudioRate)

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
		c.dec.OnFrame = func(data []byte) {
			if r.OnFrame != nil {
				r.OnFrame(name, data)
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
		c.audio = c.disc.Process(c.base, c.audio[:0])
		c.dec.Process(c.audio)
	}
}

// Flush pushes through whatever the receiver is still holding, by feeding
// it a moment of silence. Call it when the input ends, or the last message
// of a recording can be left undecoded inside the filters.
func (r *Receiver) Flush() {
	silence := make([]complex64, r.rate/AudioRate*(2*afcDelay+AudioRate/20))
	r.Process(silence)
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
		c.correct.SetShift(-r.tuner.offset / AudioRate)
		c.tuned = c.correct.Process(c.held[done:done+afcHop], c.tuned)
		done += afcHop
	}
	c.held = c.held[:copy(c.held, c.held[done:])]
	return c.tuned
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
