package dsp

import (
	"math"
	"math/cmplx"
	"testing"
)

func tone(freq float64, n int) []complex64 {
	out := make([]complex64, n)
	for i := range out {
		out[i] = complex64(cmplx.Rect(1, 2*math.Pi*freq*float64(i)))
	}
	return out
}

func power(x []complex64) float64 {
	var p float64
	for _, v := range x {
		p += float64(real(v)*real(v) + imag(v)*imag(v))
	}
	return p / float64(len(x))
}

func TestLowPassResponse(t *testing.T) {
	taps := LowPass(101, 0.1)
	gain := func(freq float64) float64 {
		var acc complex128
		for i, h := range taps {
			acc += complex(float64(h), 0) * cmplx.Rect(1, -2*math.Pi*freq*float64(i))
		}
		return cmplx.Abs(acc)
	}
	if g := gain(0); math.Abs(g-1) > 1e-6 {
		t.Errorf("DC gain %v, want 1", g)
	}
	if g := gain(0.05); math.Abs(g-1) > 0.01 {
		t.Errorf("passband gain %v, want ~1", g)
	}
	if g := gain(0.1); math.Abs(g-0.5) > 0.02 {
		t.Errorf("gain at cutoff %v, want ~0.5", g)
	}
	if g := gain(0.15); g > 0.01 {
		t.Errorf("stopband gain %v, want < 0.01", g)
	}
}

func TestFIRStreaming(t *testing.T) {
	// Filtering in pieces must give the same answer as filtering at once.
	in := make([]float32, 500)
	for i := range in {
		in[i] = float32(math.Sin(float64(i) * 0.3))
	}
	taps := LowPass(21, 0.2)
	whole := NewFIR(taps).Process(in, nil)
	f := NewFIR(taps)
	var pieces []float32
	for i := 0; i < len(in); i += 7 {
		pieces = f.Process(in[i:min(i+7, len(in))], pieces)
	}
	if len(whole) != len(in) || len(pieces) != len(in) {
		t.Fatalf("lengths %d and %d, want %d", len(whole), len(pieces), len(in))
	}
	for i := range whole {
		if whole[i] != pieces[i] {
			t.Fatalf("sample %d differs: %v vs %v", i, whole[i], pieces[i])
		}
	}
}

func TestDecimator(t *testing.T) {
	const decim = 8
	taps := LowPass(129, 0.03)
	run := func(freq float64, chunk int) []complex64 {
		d := NewDecimator(taps, 0.2, decim)
		in := tone(freq, 8000)
		var out []complex64
		for i := 0; i < len(in); i += chunk {
			out = d.Process(in[i:min(i+chunk, len(in))], out)
		}
		return out[len(taps)/decim+1:] // skip the filter warm-up
	}

	// A tone slightly above the offset comes out near DC at full strength,
	// at the frequency difference scaled by the decimation.
	out := run(0.201, 8000)
	if p := power(out); math.Abs(p-1) > 0.02 {
		t.Errorf("wanted tone power %v, want ~1", p)
	}
	step := cmplx.Phase(complex128(out[11] * complex(real(out[10]), -imag(out[10]))))
	if want := 2 * math.Pi * 0.001 * decim; math.Abs(step-want) > 1e-3 {
		t.Errorf("phase step %v, want %v", step, want)
	}

	// A tone elsewhere is removed.
	if p := power(run(-0.2, 8000)); p > 1e-4 {
		t.Errorf("unwanted tone power %v, want ~0", p)
	}

	// Chunk size, including chunks smaller than the decimation, does not
	// change the output.
	a, b := run(0.201, 8000), run(0.201, 3)
	if len(a) != len(b) {
		t.Fatalf("lengths differ: %d vs %d", len(a), len(b))
	}
	for i := range a {
		if cmplx.Abs(complex128(a[i]-b[i])) > 1e-5 {
			t.Fatalf("sample %d differs: %v vs %v", i, a[i], b[i])
		}
	}
}

func TestDiscriminator(t *testing.T) {
	var d Discriminator
	out := d.Process(tone(0.05, 100), nil)
	for i, v := range out[1:] {
		if want := 2 * math.Pi * 0.05; math.Abs(float64(v)-want) > 1e-4 {
			t.Fatalf("sample %d = %v, want %v", i+1, v, want)
		}
	}
}

func TestFFT(t *testing.T) {
	const n = 64
	fft := NewFFT(n)

	// A tone lands in exactly one bin, positive or negative.
	for _, bin := range []int{0, 5, n - 3} {
		x := tone(float64(bin)/n, n)
		fft.Transform(x)
		for k, v := range x {
			want := 0.0
			if k == bin {
				want = n
			}
			if math.Abs(cmplx.Abs(complex128(v))-want) > 1e-3 {
				t.Errorf("tone in bin %d: bin %d has magnitude %v", bin, k, cmplx.Abs(complex128(v)))
			}
		}
	}

	// Against the definition, on arbitrary input.
	x := make([]complex64, n)
	for i := range x {
		x[i] = complex(float32(math.Sin(float64(i*i))), float32(math.Cos(float64(3*i))))
	}
	want := make([]complex128, n)
	for k := range want {
		for i, v := range x {
			want[k] += complex128(v) * cmplx.Rect(1, -2*math.Pi*float64(k*i)/n)
		}
	}
	fft.Transform(x)
	for k := range want {
		if cmplx.Abs(complex128(x[k])-want[k]) > 1e-3 {
			t.Errorf("bin %d: got %v, want %v", k, x[k], want[k])
		}
	}
}

func TestRotator(t *testing.T) {
	// Shifting a 1 kHz tone by -1 kHz leaves a constant.
	const rate = 48000.0
	var r Rotator
	r.SetShift(-1000 / rate)
	in := tone(1000/rate, 1000)
	// In pieces, to check that the phase carries over.
	out := r.Process(in[:333], nil)
	out = r.Process(in[333:], out)
	for i, v := range out {
		if cmplx.Abs(complex128(v-out[0])) > 1e-3 {
			t.Fatalf("sample %d is %v, not the constant %v", i, v, out[0])
		}
	}

	var still Rotator
	if got := still.Process(in, nil); len(got) != len(in) || got[7] != in[7] {
		t.Error("a zero shift changed the signal")
	}
}
