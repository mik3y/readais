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
	// heldDelay is how far behind slicer 4 decides: further than any of
	// the others, which have to find a flag before it gets there.
	heldDelay = midWindow/2 + 2*samplesPerSymbol
	// postFilterTaps is the length of the post-detection filter.
	postFilterTaps = 41
	// historySize is how many samples are kept for looking back at a
	// frame once it has been decoded. The longest frame lasts five slots,
	// which is 6400 samples.
	historySize = 8192
	// dedupeSamples is how long an identical frame is suppressed: one slot.
	dedupeSamples = AudioRate * 2 / 75
)

// Channel decodes one AIS channel from discriminator samples at AudioRate.
// The scale of the samples does not matter.
//
// There is no clock recovery loop. Instead every one of the five possible
// sampling phases is decoded in parallel, with four different slicing
// thresholds, and the CRC picks the winners. Identical frames found by more
// than one decoder are reported once.
type Channel struct {
	// OnFrame receives the data bytes of each valid frame, and where in
	// the stream it was. The slice is only valid during the call.
	OnFrame func(data []byte, at Span)

	lpf      *dsp.FIR
	filtered []float32

	n    int                // samples processed
	ring [midWindow]float32 // most recent filtered samples
	// history holds a longer stretch of filtered samples, enough for the
	// longest frame, indexed by sample number modulo its length.
	history [historySize]float32

	zero, trail, centre [samplesPerSymbol]phase
	// held is the fourth set of decoders; see trained.
	held [samplesPerSymbol]trained

	recent [4]recentFrame
	next   int
	// pending is a repaired frame waiting to see whether another decoder
	// produces the same frame without needing repair.
	pending    []byte
	pendingAt  Span
	pendingDue int // sample number at which to stop waiting; 0 if none
}

// trained is a decoder whose threshold is measured once per burst and then
// held.
//
// Every burst opens with a preamble of 24 alternating bits, there for just
// this purpose: its two tones are present in equal measure, so its average
// level is exactly the midpoint between them, whatever the data that
// follows. Averaging over 100 samples also makes it far less noisy than
// the extremes the adaptive slicers go by, which matters most for weak
// signals.
//
// The preamble can only be recognised in hindsight, when the start flag
// after it has been seen. So this decoder runs heldDelay samples behind the
// others, and lets them find the flags: when any of them reports one, the
// threshold is measured from the samples before it, and this decoder
// starts a frame at the sample after it.
type trained struct {
	phase
	threshold float32
	startAt   int // sample number of the first bit after the flag; 0 if none
}

// Span says which samples a frame occupied.
type Span struct {
	// Start and End are sample numbers, counted from the first sample
	// given to Process. They cover the frame's data and checksum.
	Start, End int
	// Level is the value midway between the frame's two tones, in the
	// units of the input. For a discriminator that is the frequency the
	// transmission was centred on.
	Level float32
	// Repaired says the frame failed its CRC as received and was put
	// right by error correction.
	Repaired bool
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
		lpf: dsp.NewFIR(dsp.LowPass(postFilterTaps, 6000.0/AudioRate)),
	}
	// Each slicer decides a sample that is a different distance behind
	// the newest one, which is needed to place its frames in the stream.
	for i := range c.zero {
		c.zero[i].OnFrame = func(data []byte) { c.frame(data, 0, false) }
		c.trail[i].OnFrame = func(data []byte) { c.frame(data, trailDelay, false) }
		c.centre[i].OnFrame = func(data []byte) { c.frame(data, midWindow/2, false) }
		c.zero[i].OnRepaired = func(data []byte) { c.frame(data, 0, true) }
		c.trail[i].OnRepaired = func(data []byte) { c.frame(data, trailDelay, true) }
		c.centre[i].OnRepaired = func(data []byte) { c.frame(data, midWindow/2, true) }
		c.held[i].OnFrame = func(data []byte) { c.frame(data, heldDelay, false) }
		c.held[i].OnRepaired = func(data []byte) { c.frame(data, heldDelay, true) }
		c.zero[i].OnFlag = func() { c.flag(i, 0) }
		c.trail[i].OnFlag = func() { c.flag(i, trailDelay) }
		c.centre[i].OnFlag = func() { c.flag(i, midWindow/2) }
	}
	c.SetRepair(true)
	return c
}

// SetRepair turns error correction on or off. It is on by default.
//
// When a frame fails its CRC by what looks like a single wrong decision,
// the decoder can put it right, which recovers roughly a third more of the
// weakest messages. The price is a small rise in the chance of passing a
// wrong message as genuine; see hdlc.Deframer.
func (c *Channel) SetRepair(on bool) {
	var test func([]byte) bool
	if on {
		test = plausible
	}
	for i := range c.zero {
		c.zero[i].Repair, c.trail[i].Repair, c.centre[i].Repair, c.held[i].Repair = test, test, test, test
	}
}

// Process consumes discriminator samples.
func (c *Channel) Process(samples []float32) {
	c.filtered = c.lpf.Process(samples, c.filtered[:0])
	for _, v := range c.filtered {
		p := c.n % samplesPerSymbol
		c.history[c.n%historySize] = v

		// Slicer 1: threshold at zero. Right when the tuner is on
		// frequency, and unaffected by noise around the burst.
		c.zero[p].push(v)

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
		c.trail[(c.n-trailDelay+midWindow)%samplesPerSymbol].push(c.ring[(c.n-trailDelay+midWindow)%midWindow] - mid)

		// Slicer 3 decides the sample in the middle of the window. Seeing
		// both sides gives a steadier threshold for bursts that are
		// followed by more signal, and it decodes some that slicer 2
		// does not.
		c.centre[p].push(c.ring[(c.n+midWindow/2)%midWindow] - mid)

		// Slicer 4: the threshold measured from the burst's preamble.
		if at := c.n - heldDelay; at >= 0 {
			h := &c.held[at%samplesPerSymbol]
			soft := c.history[at%historySize] - h.threshold
			if at == h.startAt {
				// The flag has just ended. Its last sample sets the
				// tone that the first bit is compared with.
				h.Start()
				h.level = c.history[(at-samplesPerSymbol+historySize)%historySize] > h.threshold
			}
			h.push(soft)
		}

		c.n++
		if c.pendingDue != 0 && c.n >= c.pendingDue {
			c.release()
		}
	}
}

// flag is called when one of the first three slicers recognises a flag on
// sampling phase p. delay is how far behind the newest sample that slicer
// decides.
func (c *Channel) flag(p, delay int) {
	end := c.n - delay // the sample that completed the flag
	const (
		flagSamples     = 8 * samplesPerSymbol
		preambleSamples = 20 * samplesPerSymbol // a whole number of its 4-bit cycles
	)
	if end < flagSamples+preambleSamples {
		return
	}
	var sum float32
	for i := end - flagSamples - preambleSamples; i < end-flagSamples; i++ {
		sum += c.history[i%historySize]
	}
	h := &c.held[p]
	h.threshold = sum / preambleSamples
	h.startAt = end + samplesPerSymbol
}

// Flush reports anything still being held back. Call it when the input
// ends.
func (c *Channel) Flush() {
	if c.pendingDue != 0 {
		c.release()
	}
}

// release reports the pending repaired frame.
func (c *Channel) release() {
	c.pendingDue = 0
	c.report(c.pending, c.pendingAt)
}

// push takes one sample, as its distance above the slicing threshold.
func (p *phase) push(soft float32) {
	level, confidence := soft > 0, soft
	if !level {
		confidence = -soft
	}
	// NRZI: a change of tone is a 0, no change is a 1.
	if level == p.level {
		p.PushSoft(1, confidence)
	} else {
		p.PushSoft(0, confidence)
	}
	p.level = level
}

// frame handles a frame that passed its CRC, as received or after repair.
// delay is how many samples behind the newest one its final bit was
// decided.
func (c *Channel) frame(data []byte, delay int, repaired bool) {
	if !plausible(data) {
		return
	}
	for i := range c.recent {
		r := &c.recent[i]
		if r.data != nil && c.n-r.at < dedupeSamples && bytes.Equal(r.data, data) {
			return
		}
	}
	at := c.span(len(data), delay)
	at.Repaired = repaired

	// The decoders see the end of a frame at slightly different moments.
	// If the first to deliver it needed repair, wait for the slowest of
	// the others before saying so: one of them may have it clean.
	if c.pendingDue != 0 {
		if bytes.Equal(c.pending, data) {
			if repaired {
				return
			}
			c.pendingDue = 0 // the clean copy replaces the repaired one
		} else {
			c.release()
		}
	}
	if repaired {
		c.pending = append(c.pending[:0], data...)
		c.pendingAt, c.pendingDue = at, c.n+heldDelay+samplesPerSymbol
		return
	}
	c.report(data, at)
}

// report passes a frame on and remembers it, so that copies from other
// decoders are dropped.
func (c *Channel) report(data []byte, at Span) {
	r := &c.recent[c.next]
	c.next = (c.next + 1) % len(c.recent)
	r.data = append(r.data[:0], data...)
	r.at = c.n
	if c.OnFrame != nil {
		c.OnFrame(data, at)
	}
}

// span works out where a frame that has just ended was.
func (c *Channel) span(dataBytes, delay int) Span {
	// The frame is recognised on the last bit of its end flag. Before the
	// flag's eight bits come the checksum and the data. Stuffed bits make
	// the true start slightly earlier than this; no matter.
	end := c.n - delay - 8*samplesPerSymbol
	start := end - (dataBytes+2)*8*samplesPerSymbol
	start = max(start, c.n-historySize+1, 0)
	lo, hi := c.history[start%historySize], c.history[start%historySize]
	for i := start; i < end; i++ {
		v := c.history[i%historySize]
		if v < lo {
			lo = v
		} else if v > hi {
			hi = v
		}
	}
	return Span{Start: start, End: end, Level: (lo + hi) / 2}
}
