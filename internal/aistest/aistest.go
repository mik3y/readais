// Package aistest generates synthetic AIS radio signals for tests.
package aistest

import (
	"math"
	"math/rand"

	"github.com/mik3y/readais/internal/hdlc"
)

const (
	baud      = 9600
	deviation = 2400 // Hz; GMSK modulation index 0.5
	bt        = 0.4  // Gaussian filter bandwidth-time product
)

// Signal is a buffer of complex baseband samples that bursts and noise can
// be added to.
type Signal struct {
	Rate    int
	Samples []complex64
}

// NewSignal returns a silent signal of n samples at the given rate, which
// must be a multiple of 9600.
func NewSignal(rate, n int) *Signal {
	return &Signal{Rate: rate, Samples: make([]complex64, n)}
}

// Burst describes one transmission.
type Burst struct {
	Data      []byte  // message bytes; framing and CRC are added
	Start     int     // sample index of the start of the burst
	Offset    float64 // carrier frequency in Hz relative to the signal centre
	Amplitude float64
	FlipBit   int // if > 0, invert this on-air bit to simulate corruption
}

// Add modulates b as GMSK and mixes it into the signal.
func (s *Signal) Add(b Burst) {
	sps := s.Rate / baud

	// A real transmitter takes up to eight bit periods to reach full power
	// before the preamble, and switches off within a bit or so of the end
	// flag. What follows a burst on the air is noise, not more signal.
	bits := append(make([]byte, 0, 512), 0, 1, 0, 1, 0, 1, 0, 1)
	bits = append(bits, hdlc.Encode(b.Data)...)
	bits = append(bits, 0, 1)
	rampUp, rampDown := 4*sps, sps
	if b.FlipBit > 0 {
		bits[b.FlipBit] ^= 1
	}

	// NRZI: a 0 toggles the tone, a 1 keeps it.
	nrz := make([]float64, 0, len(bits)*sps)
	level := 1.0
	for _, bit := range bits {
		if bit == 0 {
			level = -level
		}
		for i := 0; i < sps; i++ {
			nrz = append(nrz, level)
		}
	}

	// Gaussian pulse shaping, spanning two symbols either side.
	half := 2 * sps
	g := make([]float64, 2*half+1)
	var sum float64
	for i := range g {
		t := float64(i-half) / float64(sps) // in symbols
		g[i] = math.Exp(-2 * math.Pi * math.Pi * bt * bt * t * t / math.Ln2)
		sum += g[i]
	}

	phase := 0.0
	for n := range nrz {
		var f float64
		for i, w := range g {
			k := min(max(n+i-half, 0), len(nrz)-1)
			f += w * nrz[k]
		}
		f = f/sum*deviation + b.Offset
		phase += 2 * math.Pi * f / float64(s.Rate)
		idx := b.Start + n
		if idx >= len(s.Samples) {
			break
		}
		amp := b.Amplitude
		if n < rampUp {
			amp *= float64(n) / float64(rampUp)
		} else if left := len(nrz) - n; left < rampDown {
			amp *= float64(left) / float64(rampDown)
		}
		sin, cos := math.Sincos(phase)
		s.Samples[idx] += complex(float32(amp*cos), float32(amp*sin))
	}
}

// AddNoise adds white Gaussian noise with the given standard deviation per
// I and Q component.
func (s *Signal) AddNoise(sigma float64, rng *rand.Rand) {
	for i := range s.Samples {
		s.Samples[i] += complex(float32(rng.NormFloat64()*sigma), float32(rng.NormFloat64()*sigma))
	}
}

// U8 quantises the signal to interleaved unsigned 8-bit I/Q, as an RTL-SDR
// would deliver it. Full scale is +-1.
func (s *Signal) U8() []byte {
	out := make([]byte, 0, 2*len(s.Samples))
	q := func(v float32) byte {
		return byte(min(max(math.Round(float64(v)*127.5+127.5), 0), 255))
	}
	for _, x := range s.Samples {
		out = append(out, q(real(x)), q(imag(x)))
	}
	return out
}

// Dearmor converts an AIVDM payload back into message bytes. It is the
// inverse of nmea.Armor.
func Dearmor(payload string, fillBits int) []byte {
	nbits := len(payload)*6 - fillBits
	out := make([]byte, (nbits+7)/8)
	for i := 0; i < nbits; i++ {
		c := payload[i/6] - 48
		if c > 40 {
			c -= 8
		}
		if c>>(5-i%6)&1 != 0 {
			out[i/8] |= 0x80 >> (i % 8)
		}
	}
	return out
}
