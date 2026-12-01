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
// Each channel is shifted to baseband and decimated to AudioRate, filtered
// to the channel width, FM-demodulated and handed to a Channel.
type Receiver struct {
	// OnFrame receives each valid frame and the channel ('A' or 'B') it
	// arrived on. The slice is only valid during the call.
	OnFrame func(channel byte, data []byte)

	iq    []complex64
	chans [2]*iqChannel
}

type iqChannel struct {
	decim  *dsp.Decimator
	narrow *dsp.Decimator
	disc   dsp.Discriminator
	dec    *Channel

	wide, base []complex64
	audio      []float32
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

	// Stage 1 only has to stop aliasing: after decimation anything further
	// than 40 kHz from the channel centre would fold onto the wanted
	// +-8 kHz. That also removes the other AIS channel, 50 kHz away.
	n1 := int(3.3*fs/32000) | 1
	stage1 := dsp.LowPass(n1, 24000/fs)
	// Stage 2 sets the bandwidth seen by the discriminator. The signal is
	// about +-7 kHz wide; a little extra leaves room for tuner error.
	stage2 := dsp.LowPass(31, 8500.0/AudioRate)

	r := &Receiver{}
	for i, name := range []byte{'A', 'B'} {
		offset := float64(ChannelOffset) / fs
		if name == 'A' {
			offset = -offset
		}
		c := &iqChannel{
			decim:  dsp.NewDecimator(stage1, offset, decim),
			narrow: dsp.NewDecimator(stage2, 0, 1),
			dec:    NewChannel(),
		}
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
		c.base = c.narrow.Process(c.wide, c.base[:0])
		c.audio = c.disc.Process(c.base, c.audio[:0])
		c.dec.Process(c.audio)
	}
}

var u8ToFloat = func() (t [256]float32) {
	for i := range t {
		t[i] = (float32(i) - 127.5) / 127.5
	}
	return
}()
