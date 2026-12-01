package dsp

import (
	"math"
	"math/bits"
)

// FFT computes discrete Fourier transforms of one fixed size.
type FFT struct {
	n       int
	rev     []int       // bit-reversed index of each position
	twiddle []complex64 // e^{-2*pi*i*k/n} for k < n/2
}

// NewFFT returns a transform of size n, which must be a power of two.
func NewFFT(n int) *FFT {
	if n < 2 || n&(n-1) != 0 {
		panic("dsp: FFT size must be a power of two")
	}
	f := &FFT{n: n, rev: make([]int, n), twiddle: make([]complex64, n/2)}
	shift := bits.UintSize - bits.TrailingZeros(uint(n))
	for i := range f.rev {
		f.rev[i] = int(bits.Reverse(uint(i)) >> shift)
	}
	for k := range f.twiddle {
		s, c := math.Sincos(-2 * math.Pi * float64(k) / float64(n))
		f.twiddle[k] = complex(float32(c), float32(s))
	}
	return f
}

// Size returns the transform size.
func (f *FFT) Size() int { return f.n }

// Transform replaces x, which must have Size elements, with its transform.
// Element k of the result is the component at k/Size of the sample rate;
// the upper half holds the negative frequencies.
func (f *FFT) Transform(x []complex64) {
	// The textbook iterative radix-2 algorithm: reorder, then combine
	// pairs of ever longer sub-transforms.
	for i, j := range f.rev {
		if i < j {
			x[i], x[j] = x[j], x[i]
		}
	}
	for size := 2; size <= f.n; size <<= 1 {
		half, step := size/2, f.n/size
		for start := 0; start < f.n; start += size {
			for k := 0; k < half; k++ {
				a, b := x[start+k], x[start+k+half]*f.twiddle[k*step]
				x[start+k], x[start+k+half] = a+b, a-b
			}
		}
	}
}
