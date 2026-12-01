package demod

import (
	"math"
	"slices"
	"sort"

	"github.com/mik3y/readais/internal/dsp"
)

const (
	afcSize = 1024        // samples per spectrum
	afcHop  = afcSize / 4 // spectra overlap, so that each burst is seen several times
	// The two spectral lines are BaudRate apart, which is 204.8 spectrum
	// bins: try the whole numbers either side.
	afcGapLow  = BaudRate * afcSize / AudioRate
	afcGapHigh = afcGapLow + 1
	// afcDelay is how far, in samples, correction trails measurement:
	// long enough for a quorum of spectra to have seen a burst before its
	// first sample is corrected.
	afcDelay = 3 * afcSize
	// afcMinScore is how far the pair of lines must stand above the
	// typical spectrum bin. Noise alone stays below about 10.
	afcMinScore = 15

	// A correction is adopted when afcQuorum of the last afcMemory
	// estimates agree to within afcAgree Hz. Transmitters may themselves
	// be up to about 500 Hz off, so estimates from different ships
	// scatter by that much.
	afcMemory = 8
	afcQuorum = 3
	afcAgree  = 500.0
	// afcDeadband is the change too small to be worth applying.
	afcDeadband = 50.0
	// MaxFrequencyError is the largest tuner error, in Hz, that the
	// receiver can measure and correct. 1 ppm is 162 Hz.
	MaxFrequencyError = 8000.0
)

// freqEstimator measures how far off frequency the signals on one channel
// are, without decoding them.
//
// It relies on a property of the modulation. AIS uses GMSK with a
// modulation index of one half: over one bit the phase of the carrier turns
// by a quarter circle, forwards for one tone and backwards for the other.
// Squaring the signal doubles every phase, so each bit now turns it by half
// a circle, and a signal doing that is, on average, the sum of two steady
// tones half the baud rate either side of (twice) the carrier. Data that
// looked like noise in the spectrum becomes two sharp lines exactly 9600 Hz
// apart, and the point midway between them gives the carrier frequency.
type freqEstimator struct {
	fft    *dsp.FFT
	window []float32
	buf    []complex64 // samples waiting to fill a spectrum
	work   []complex64
	power  []float32
	sample []float32

	// onEstimate receives the carrier offset in Hz found in each stretch
	// of signal that clearly contains a transmission.
	onEstimate func(hz float64)
}

func newFreqEstimator() *freqEstimator {
	e := &freqEstimator{
		fft:    dsp.NewFFT(afcSize),
		window: make([]float32, afcSize),
		work:   make([]complex64, afcSize),
		power:  make([]float32, afcSize),
		sample: make([]float32, afcSize/8),
	}
	for i := range e.window {
		// Hann window: keeps a strong line from leaking over its
		// neighbours.
		e.window[i] = float32(0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/afcSize))
	}
	return e
}

// process consumes baseband samples at AudioRate.
func (e *freqEstimator) process(in []complex64) {
	e.buf = append(e.buf, in...)
	for len(e.buf) >= afcSize {
		e.block(e.buf[:afcSize])
		e.buf = e.buf[:copy(e.buf, e.buf[afcHop:])]
	}
}

func (e *freqEstimator) block(x []complex64) {
	for i, v := range x {
		e.work[i] = v * v * complex(e.window[i], 0)
	}
	e.fft.Transform(e.work)
	for i, v := range e.work {
		e.power[i] = real(v)*real(v) + imag(v)*imag(v)
	}

	// Find the pair of bins, one line spacing apart, holding the most
	// power. Bin k of the squared signal is at k*AudioRate/afcSize Hz,
	// wrapping to negative frequencies in the upper half.
	at := func(k int) float32 { return e.power[(k%afcSize+afcSize)%afcSize] }
	best, bestLow, bestGap := float32(0), 0, 0
	for k := 0; k < afcSize; k++ {
		for _, gap := range [2]int{afcGapLow, afcGapHigh} {
			// Geometric mean: both lines must be there.
			if p := at(k) * at(k+gap); p > best {
				best, bestLow, bestGap = p, k, gap
			}
		}
	}
	// Compare with the typical bin to tell lines from noise. The mean
	// would be dragged up by the lines themselves; the median is not.
	median := e.median()
	if median == 0 || math.Sqrt(float64(best)) < afcMinScore*float64(median) {
		return // silence, or nothing standing out
	}

	// Refine each line's position by fitting a parabola through the peak
	// bin and its neighbours, then take the midpoint.
	low := float64(bestLow) + e.peakOffset(bestLow)
	high := float64(bestLow+bestGap) + e.peakOffset(bestLow+bestGap)
	mid := (low + high) / 2
	if mid >= afcSize/2 {
		mid -= afcSize
	}
	// mid is in bins of the squared signal, which is at twice the carrier.
	hz := mid * AudioRate / afcSize / 2
	if e.onEstimate != nil {
		e.onEstimate(hz)
	}
}

func (e *freqEstimator) peakOffset(k int) float64 {
	at := func(k int) float64 {
		return math.Log(float64(e.power[(k%afcSize+afcSize)%afcSize]) + 1e-30)
	}
	a, b, c := at(k-1), at(k), at(k+1)
	if d := a - 2*b + c; d < 0 {
		return math.Max(-0.5, math.Min(0.5, 0.5*(a-c)/d))
	}
	return 0
}

// tunerTracker turns individual offset estimates into a steady figure for
// how far off frequency the tuner is.
//
// One estimate proves little: it may be a false alarm, or a transmitter
// that is itself off frequency. The tuner's error, though, is common to
// everything received, so it shows up as the value the estimates keep
// agreeing on.
type tunerTracker struct {
	recent []float64 // the last afcMemory estimates, oldest first
	offset float64   // Hz
	locked bool
}

func (t *tunerTracker) add(hz float64) {
	if math.Abs(hz) > MaxFrequencyError {
		return
	}
	if len(t.recent) == afcMemory {
		copy(t.recent, t.recent[1:])
		t.recent = t.recent[:afcMemory-1]
	}
	t.recent = append(t.recent, hz)

	// The median is a member of the largest cluster whenever that cluster
	// is a majority; then average the cluster for a finer figure.
	sorted := append([]float64(nil), t.recent...)
	sort.Float64s(sorted)
	median := sorted[len(sorted)/2]
	var sum float64
	n := 0
	for _, v := range sorted {
		if math.Abs(v-median) <= afcAgree {
			sum += v
			n++
		}
	}
	if n < afcQuorum || 2*n <= len(sorted) {
		return
	}
	if target := sum / float64(n); !t.locked || math.Abs(target-t.offset) > afcDeadband {
		t.offset, t.locked = target, true
	}
}

// median returns the median power of the spectrum, near enough: it looks
// at every eighth bin.
func (e *freqEstimator) median() float32 {
	for i := range e.sample {
		e.sample[i] = e.power[i*8]
	}
	slices.Sort(e.sample)
	return e.sample[len(e.sample)/2]
}
