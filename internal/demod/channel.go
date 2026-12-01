// Package demod recovers AIS frames from radio samples.
//
// Channel works on the output of an FM discriminator for a single AIS
// channel. Receiver sits in front of it and turns wideband IQ samples
// covering both AIS channels into two discriminator streams.
package demod

import (
	"bytes"

	"github.com/mik3y/readais/internal/dsp"
	"github.com/mik3y/readais/internal/hdlc"
)

const (
	// AudioRate is the sample rate Channel expects, in Hz.
	AudioRate = 48000
	// BaudRate is the AIS symbol rate.
	BaudRate = 9600

	samplesPerSymbol = AudioRate / BaudRate // 5

	// midWindow is the span, in samples, used to find the midpoint between
	// the two FSK tones. NRZI plus bit stuffing guarantees a transition at
	// least every 7 bits, so 12 bits always contains both tones.
	midWindow = 12 * samplesPerSymbol
	// trailDelay is how far behind the newest sample slicer 2 decides.
	trailDelay = 2 * samplesPerSymbol
	// dedupeSamples is how long an identical frame is suppressed: one slot.
	dedupeSamples = AudioRate * 2 / 75
)

// Channel decodes one AIS channel from discriminator samples at AudioRate.
// The scale of the samples does not matter.
//
// There is no clock recovery loop. Instead every one of the five possible
// sampling phases is decoded in parallel, with three different slicing
// thresholds, and the CRC picks the winners. Identical frames found by more
// than one decoder are reported once.
type Channel struct {
	// OnFrame receives the data bytes of each valid frame. The slice is
	// only valid during the call.
	OnFrame func(data []byte)

	lpf      *dsp.FIR
	filtered []float32

	n    int                // samples processed
	ring [midWindow]float32 // most recent filtered samples

	zero, trail, centre [samplesPerSymbol]phase

	recent [4]recentFrame
	next   int
}

// phase is a decoder locked to one sampling phase.
type phase struct {
	level bool
	hdlc.Deframer
}

type recentFrame struct {
	data []byte
	at   int
}

// NewChannel returns a ready decoder.
func NewChannel() *Channel {
	c := &Channel{
		// Post-detection filter. The GMSK data sits in roughly the first
		// 5 kHz of the discriminator output; everything above is noise. The
		// length and cutoff were chosen by sweeping them against the sample
		// recordings (see recordings_test.go).
		lpf: dsp.NewFIR(dsp.LowPass(41, 6000.0/AudioRate)),
	}
	for i := range c.zero {
		c.zero[i].OnFrame = c.frame
		c.trail[i].OnFrame = c.frame
		c.centre[i].OnFrame = c.frame
	}
	return c
}

// Process consumes discriminator samples.
func (c *Channel) Process(samples []float32) {
	c.filtered = c.lpf.Process(samples, c.filtered[:0])
	for _, v := range c.filtered {
		p := c.n % samplesPerSymbol

		// Slicer 1: threshold at zero. Right when the tuner is on
		// frequency, and unaffected by noise around the burst.
		c.zero[p].push(v > 0)

		// Slicers 2 and 3: threshold halfway between the extremes seen in
		// a window of recent samples. This follows the shift in level
		// caused by the tuner being off frequency, which moves the whole
		// waveform up or down. The two differ in which sample of the
		// window they decide.
		c.ring[c.n%midWindow] = v
		lo, hi := c.ring[0], c.ring[0]
		for _, r := range c.ring[1:] {
			if r < lo {
				lo = r
			} else if r > hi {
				hi = r
			}
		}
		mid := (lo + hi) / 2

		// Slicer 2 decides a sample near the new end of the window, so the
		// threshold comes almost entirely from what preceded it. That
		// matters at the end of a burst: the transmitter switches off
		// right after the end flag, and a window reaching past it would
		// be measuring noise.
		c.trail[(c.n-trailDelay+midWindow)%samplesPerSymbol].push(c.ring[(c.n-trailDelay+midWindow)%midWindow] > mid)

		// Slicer 3 decides the sample in the middle of the window. Seeing
		// both sides gives a steadier threshold for bursts that are
		// followed by more signal, and it decodes some that slicer 2
		// does not.
		c.centre[p].push(c.ring[(c.n+midWindow/2)%midWindow] > mid)

		c.n++
	}
}

func (p *phase) push(level bool) {
	// NRZI: a change of tone is a 0, no change is a 1.
	if level == p.level {
		p.Push(1)
	} else {
		p.Push(0)
	}
	p.level = level
}

func (c *Channel) frame(data []byte) {
	if !plausible(data) {
		return
	}
	for i := range c.recent {
		r := &c.recent[i]
		if r.data != nil && c.n-r.at < dedupeSamples && bytes.Equal(r.data, data) {
			return
		}
	}
	r := &c.recent[c.next]
	c.next = (c.next + 1) % len(c.recent)
	r.data = append(r.data[:0], data...)
	r.at = c.n
	if c.OnFrame != nil {
		c.OnFrame(data)
	}
}

// plausible rejects frames that passed the CRC but cannot be AIS messages.
// With several decoders chewing on noise a 16-bit CRC alone lets through the
// occasional piece of junk; these checks remove nearly all of it.
func plausible(data []byte) bool {
	// The shortest AIS messages (types 7, 10, 13) are 72 bits.
	if len(data) < 9 {
		return false
	}
	msgType := data[0] >> 2
	return msgType >= 1 && msgType <= 27
}
