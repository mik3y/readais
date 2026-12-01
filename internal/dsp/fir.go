// Package dsp holds the small set of signal-processing blocks readais needs:
// FIR filter design, a frequency-translating decimator, and an FM
// discriminator.
package dsp

import "math"

// LowPass designs a Hamming-windowed sinc low-pass filter with unity DC gain.
// cutoff is the -6 dB point as a fraction of the sample rate (0 < cutoff <
// 0.5). The transition band is roughly 3.3/numTaps wide.
func LowPass(numTaps int, cutoff float64) []float32 {
	taps := make([]float64, numTaps)
	mid := float64(numTaps-1) / 2
	var sum float64
	for i := range taps {
		x := float64(i) - mid
		h := 2 * cutoff
		if x != 0 {
			h = math.Sin(2*math.Pi*cutoff*x) / (math.Pi * x)
		}
		w := 0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(numTaps-1))
		taps[i] = h * w
		sum += taps[i]
	}
	out := make([]float32, numTaps)
	for i, t := range taps {
		out[i] = float32(t / sum)
	}
	return out
}

// FIR is a streaming real-valued FIR filter.
type FIR struct {
	taps []float32 // reversed, so the inner loop is a plain dot product
	buf  []float32
}

// NewFIR returns a filter using the given taps.
func NewFIR(taps []float32) *FIR {
	return &FIR{taps: reversed(taps), buf: make([]float32, len(taps)-1)}
}

// Process filters in, appending one output sample per input sample to out.
func (f *FIR) Process(in []float32, out []float32) []float32 {
	n := len(f.taps)
	f.buf = append(f.buf, in...)
	for i := 0; i+n <= len(f.buf); i++ {
		var acc float32
		for j, t := range f.taps {
			acc += t * f.buf[i+j]
		}
		out = append(out, acc)
	}
	keep := copy(f.buf, f.buf[len(f.buf)-(n-1):])
	f.buf = f.buf[:keep]
	return out
}

// Decimator is a streaming complex FIR low-pass filter that shifts a signal
// at Offset down to baseband and keeps one output sample out of every
// Decimation inputs. It only does filter arithmetic for the samples it keeps.
type Decimator struct {
	taps  []complex64 // reversed, pre-rotated by the frequency offset
	decim int
	buf   []complex64
	skip  int // input samples to consume before the next output

	phase, phaseStep float64 // output-rate rotation that finishes the shift
}

// NewDecimator builds a decimator. offset is the frequency to shift to 0 Hz,
// as a fraction of the input sample rate (-0.5 .. 0.5). taps is a real
// low-pass prototype at the input rate.
func NewDecimator(taps []float32, offset float64, decim int) *Decimator {
	// y[k] = sum_j h[j] x[kD-j] e^{-jw(kD-j)}
	//      = e^{-jwkD} * sum_j (h[j] e^{+jwj}) x[kD-j]
	// so the taps absorb the per-input rotation and only one rotation per
	// output sample remains.
	w := 2 * math.Pi * offset
	n := len(taps)
	ct := make([]complex64, n)
	for j, h := range taps {
		s, c := math.Sincos(w * float64(j))
		ct[n-1-j] = complex(h*float32(c), h*float32(s))
	}
	return &Decimator{
		taps:      ct,
		decim:     decim,
		buf:       make([]complex64, n-1),
		phaseStep: -w * float64(decim),
	}
}

// Process consumes in and appends the decimated baseband samples to out.
func (d *Decimator) Process(in []complex64, out []complex64) []complex64 {
	n := len(d.taps)
	d.buf = append(d.buf, in...)
	i := d.skip
	for ; i+n <= len(d.buf); i += d.decim {
		var re, im float32
		win := d.buf[i : i+n]
		for j, t := range d.taps {
			x := win[j]
			re += real(t)*real(x) - imag(t)*imag(x)
			im += real(t)*imag(x) + imag(t)*real(x)
		}
		s, c := math.Sincos(d.phase)
		out = append(out, complex(re*float32(c)-im*float32(s), re*float32(s)+im*float32(c)))
		d.phase += d.phaseStep
		if d.phase > math.Pi {
			d.phase -= 2 * math.Pi
		} else if d.phase < -math.Pi {
			d.phase += 2 * math.Pi
		}
	}
	// Keep the unconsumed tail; remember how far into it the next window
	// starts.
	start := len(d.buf) - (n - 1)
	if i < start {
		start = i
	}
	d.skip = i - start
	keep := copy(d.buf, d.buf[start:])
	d.buf = d.buf[:keep]
	return out
}

// Rotator shifts a signal in frequency by multiplying it with a rotating
// phasor. Unlike Decimator its shift can change while it runs.
type Rotator struct {
	phase, step float64
}

// SetShift sets the shift, as a fraction of the sample rate. A positive
// shift moves the signal up in frequency.
func (r *Rotator) SetShift(shift float64) { r.step = 2 * math.Pi * shift }

// Process shifts in, appending the result to out.
func (r *Rotator) Process(in []complex64, out []complex64) []complex64 {
	if r.step == 0 {
		return append(out, in...)
	}
	for _, x := range in {
		s, c := math.Sincos(r.phase)
		out = append(out, x*complex(float32(c), float32(s)))
		r.phase += r.step
		if r.phase > math.Pi {
			r.phase -= 2 * math.Pi
		} else if r.phase < -math.Pi {
			r.phase += 2 * math.Pi
		}
	}
	return out
}

// Discriminator is a polar FM discriminator. Its output is the phase advance
// per sample in radians, so a tone at f Hz reads 2*pi*f/sampleRate.
type Discriminator struct {
	prev complex64
}

// Process demodulates in, appending one output sample per input to out.
func (d *Discriminator) Process(in []complex64, out []float32) []float32 {
	prev := d.prev
	for _, x := range in {
		re := real(x)*real(prev) + imag(x)*imag(prev)
		im := imag(x)*real(prev) - real(x)*imag(prev)
		out = append(out, float32(math.Atan2(float64(im), float64(re))))
		prev = x
	}
	d.prev = prev
	return out
}

func reversed(in []float32) []float32 {
	out := make([]float32, len(in))
	for i, v := range in {
		out[len(in)-1-i] = v
	}
	return out
}
