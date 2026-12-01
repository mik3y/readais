package demod_test

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"testing"

	"github.com/mik3y/readais/internal/aistest"
	"github.com/mik3y/readais/internal/demod"
)

var (
	// A type 1 position report (168 bits) and a type 5 static report (424
	// bits), both real messages.
	msg1 = aistest.Dearmor("177KQJ5000G?tO`K>RA1wUbN0TKH", 0)
	msg5 = aistest.Dearmor("55P5TL01VIaAL@7WKO@mBplU@<PDhh000000001S;AJ::4A80?4i@E531@0000000000000", 2)
)

type frame struct {
	channel byte
	data    []byte
}

// receive runs IQ through a Receiver in awkwardly sized chunks, to exercise
// the streaming state of every stage.
func receive(t *testing.T, rate int, iq []byte) []frame {
	t.Helper()
	r, err := demod.NewReceiver(rate)
	if err != nil {
		t.Fatal(err)
	}
	var got []frame
	r.OnFrame = func(f demod.Frame) { got = append(got, frame{f.Channel, bytes.Clone(f.Data)}) }
	for len(iq) > 0 {
		n := min(2*4099, len(iq))
		r.ProcessU8(iq[:n])
		iq = iq[n:]
	}
	r.Flush()
	return got
}

func expect(t *testing.T, got []frame, want ...frame) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d frames, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].channel != want[i].channel || !bytes.Equal(got[i].data, want[i].data) {
			t.Errorf("frame %d: got %c %x, want %c %x", i, got[i].channel, got[i].data, want[i].channel, want[i].data)
		}
	}
}

func TestBothChannels(t *testing.T) {
	for _, rate := range []int{288_000, 1_536_000} {
		t.Run(fmt.Sprint(rate), func(t *testing.T) {
			sig := aistest.NewSignal(rate, rate/5)
			// Two transmissions at the same instant, one per channel: each
			// must be decoded without interference from the other.
			sig.Add(aistest.Burst{Data: msg1, Start: rate / 100, Offset: -25000, Amplitude: 0.3})
			sig.Add(aistest.Burst{Data: msg5, Start: rate / 100, Offset: +25000, Amplitude: 0.3})
			sig.Add(aistest.Burst{Data: msg1, Start: rate / 10, Offset: +25000, Amplitude: 0.3})
			sig.AddNoise(0.01, rand.New(rand.NewSource(1)))
			got := receive(t, rate, sig.U8())
			expect(t, got, frame{'A', msg1}, frame{'B', msg5}, frame{'B', msg1})
		})
	}
}

func TestFrequencyError(t *testing.T) {
	// A cheap tuner can easily be many parts per million off; 1 ppm is
	// 162 Hz here. Off-frequency signals come out of the discriminator
	// shifted up or down, and the slicers have to follow. Each offset gets
	// one short message and one long one, well spaced. Automatic frequency
	// correction is off, so that this tests the slicers alone.
	const rate = 288_000
	for _, errHz := range []float64{-3000, -2000, -1000, -300, 300, 1000, 2000, 3000} {
		t.Run(fmt.Sprint(errHz), func(t *testing.T) {
			sig := aistest.NewSignal(rate, rate/5)
			sig.Add(aistest.Burst{Data: msg1, Start: rate / 100, Offset: -25000 + errHz, Amplitude: 0.3})
			sig.Add(aistest.Burst{Data: msg5, Start: rate / 10, Offset: -25000 + errHz, Amplitude: 0.3})
			sig.AddNoise(0.01, rand.New(rand.NewSource(2)))
			r, _ := demod.NewReceiver(rate)
			r.AFC = false
			var got []frame
			r.OnFrame = func(f demod.Frame) { got = append(got, frame{f.Channel, bytes.Clone(f.Data)}) }
			r.ProcessU8(sig.U8())
			expect(t, got, frame{'A', msg1}, frame{'A', msg5})
		})
	}
}

// TestAFC puts every signal far outside what the slicers can follow by
// themselves, as a tuner 37 ppm off would.
func TestAFC(t *testing.T) {
	const rate = 288_000
	const tunerError = 7500.0
	sig := aistest.NewSignal(rate, rate/2)
	var want []frame
	for i := 0; i < 6; i++ {
		ch, offset, data := byte('A'), -25000.0, msg1
		if i%2 == 1 {
			ch, offset, data = 'B', 25000.0, msg5
		}
		sig.Add(aistest.Burst{Data: data, Start: rate/100 + i*rate/14, Offset: offset + tunerError, Amplitude: 0.2})
		want = append(want, frame{ch, data})
	}
	sig.AddNoise(0.01, rand.New(rand.NewSource(6)))
	iq := sig.U8()

	if r, _ := demod.NewReceiver(rate); true {
		if _, ok := r.FrequencyError(); ok {
			t.Error("claims to know the tuner error before hearing anything")
		}
	}
	// Everything decodes, on both channels, including the very first
	// burst, from which the error has to be measured. How the samples are
	// divided between calls must make no difference.
	for _, chunk := range []int{len(iq), 2 * 4099, 2 * 100} {
		r, err := demod.NewReceiver(rate)
		if err != nil {
			t.Fatal(err)
		}
		var got []frame
		r.OnFrame = func(f demod.Frame) { got = append(got, frame{f.Channel, bytes.Clone(f.Data)}) }
		for rest := iq; len(rest) > 0; {
			n := min(chunk, len(rest))
			r.ProcessU8(rest[:n])
			rest = rest[n:]
		}
		r.Flush()
		// The channels are decoded one after the other within a call, so
		// the order between them depends on the chunking. Compare each
		// channel's frames separately.
		for _, ch := range []byte{'A', 'B'} {
			only := func(all []frame) (out []frame) {
				for _, f := range all {
					if f.channel == ch {
						out = append(out, f)
					}
				}
				return
			}
			expect(t, only(got), only(want)...)
		}
		if hz, ok := r.FrequencyError(); !ok || math.Abs(hz-tunerError) > 100 {
			t.Errorf("measured a tuner error of %.0f Hz (known: %v), want %.0f", hz, ok, tunerError)
		}
	}

	// Without correction next to none of it is decodable.
	r, _ := demod.NewReceiver(rate)
	r.AFC = false
	var got []frame
	r.OnFrame = func(f demod.Frame) { got = append(got, frame{f.Channel, bytes.Clone(f.Data)}) }
	r.ProcessU8(iq)
	r.Flush()
	if len(got) > 1 {
		t.Errorf("decoded %d of %d frames without correction; the test is too easy", len(got), len(want))
	}
	if _, ok := r.FrequencyError(); ok {
		t.Error("reports a tuner error with AFC off")
	}
}

func TestSignalMeasurements(t *testing.T) {
	// A strong and a weak transmission, each a known distance off
	// frequency, over a known amount of noise.
	const rate = 288_000
	sig := aistest.NewSignal(rate, rate)
	sig.Add(aistest.Burst{Data: msg1, Start: rate / 2, Offset: -25000 + 400, Amplitude: 0.5})
	sig.Add(aistest.Burst{Data: msg5, Start: rate * 7 / 10, Offset: 25000 - 300, Amplitude: 0.05})
	sig.AddNoise(0.01, rand.New(rand.NewSource(8)))

	r, _ := demod.NewReceiver(rate)
	r.AFC = false
	var got []demod.Signal
	r.OnFrame = func(f demod.Frame) {
		if f.Signal == nil {
			t.Fatal("frame has no signal measurements")
		}
		got = append(got, *f.Signal)
	}
	r.ProcessU8(sig.U8())
	r.Flush()
	noiseA, noiseB := r.Noise()
	if len(got) != 2 {
		t.Fatalf("got %d frames, want 2", len(got))
	}

	// An amplitude of 0.5 is a power of 0.25, or -6 dBFS; 0.05 is 20 dB
	// less. Noise of 0.01 per component across the 288 kHz sampled comes
	// to about -51 dBFS in the roughly 17 kHz the channel filter passes.
	for i, want := range []demod.Signal{
		{Level: -6, Noise: -51, FreqError: 400},
		{Level: -26, Noise: -51, FreqError: -300},
	} {
		g := got[i]
		if math.Abs(g.Level-want.Level) > 1 || math.Abs(g.Noise-want.Noise) > 2 || math.Abs(g.FreqError-want.FreqError) > 100 {
			t.Errorf("frame %d: got %+v, want about %+v", i, g, want)
		}
		if math.Abs(g.SNR()-(want.Level-want.Noise)) > 2.5 {
			t.Errorf("frame %d: SNR %.1f dB", i, g.SNR())
		}
	}
	if math.Abs(noiseA+51) > 2 || math.Abs(noiseB+51) > 2 {
		t.Errorf("noise floors %.1f and %.1f dBFS, want about -51", noiseA, noiseB)
	}

	// With correction on, the tuner's share of the error is still
	// reported: the figure is where the transmission really was.
	sig = aistest.NewSignal(rate, rate/2)
	sig.Add(aistest.Burst{Data: msg5, Start: rate / 4, Offset: -25000 + 5000, Amplitude: 0.3})
	sig.AddNoise(0.01, rand.New(rand.NewSource(9)))
	r, _ = demod.NewReceiver(rate)
	got = nil
	r.OnFrame = func(f demod.Frame) {
		if f.Signal != nil {
			got = append(got, *f.Signal)
		}
	}
	r.ProcessU8(sig.U8())
	r.Flush()
	if len(got) != 1 || math.Abs(got[0].FreqError-5000) > 100 {
		t.Errorf("with AFC: got %+v, want one frame 5000 Hz off", got)
	}
}

func TestWeakSignal(t *testing.T) {
	// 50 bursts at roughly 13 dB signal-to-noise in the channel bandwidth.
	// This is a regression guard for sensitivity rather than a hard spec.
	const rate = 288_000
	const n = 50
	slot := rate * 4 / 75 // two slots per burst
	sig := aistest.NewSignal(rate, slot*(n+1))
	for i := 0; i < n; i++ {
		sig.Add(aistest.Burst{Data: msg1, Start: slot/4 + i*slot, Offset: 25000, Amplitude: 0.05})
	}
	sig.AddNoise(0.03, rand.New(rand.NewSource(3)))
	got := receive(t, rate, sig.U8())
	for _, f := range got {
		if f.channel != 'B' || !bytes.Equal(f.data, msg1) {
			t.Fatalf("decoded a frame that was never sent: %c %x", f.channel, f.data)
		}
	}
	t.Logf("decoded %d of %d weak bursts", len(got), n)
	if len(got) < n*8/10 {
		t.Errorf("decoded only %d of %d", len(got), n)
	}
}

// TestWeakSignalOffFrequency is TestWeakSignal with every transmitter 500 Hz
// off, as real ones are allowed to be. A threshold at zero is then wrong by
// a fifth of the distance between the tones, and the thresholds that adapt
// to recent extremes are too noisy for signals this weak. The slicer that
// measures each burst's preamble is what decodes these.
func TestWeakSignalOffFrequency(t *testing.T) {
	const rate = 288_000
	const n = 50
	slot := rate * 4 / 75
	for _, offset := range []float64{-500, 500} {
		sig := aistest.NewSignal(rate, slot*(n+1))
		for i := 0; i < n; i++ {
			sig.Add(aistest.Burst{Data: msg1, Start: slot/4 + i*slot, Offset: 25000 + offset, Amplitude: 0.05})
		}
		sig.AddNoise(0.03, rand.New(rand.NewSource(3)))
		r, _ := demod.NewReceiver(rate)
		r.AFC = false      // so that the offset reaches the slicers
		r.SetRepair(false) // and nothing papers over their mistakes
		got := 0
		r.OnFrame = func(f demod.Frame) {
			if f.Channel != 'B' || !bytes.Equal(f.Data, msg1) {
				t.Fatalf("decoded a frame that was never sent: %x", f.Data)
			}
			got++
		}
		r.ProcessU8(sig.U8())
		r.Flush()
		t.Logf("%+.0f Hz: decoded %d of %d weak bursts", offset, got, n)
		if got < n*9/10 {
			t.Errorf("%+.0f Hz: decoded only %d of %d", offset, got, n)
		}
	}
}

// TestRepair measures what error correction adds at the edge of reception.
func TestRepair(t *testing.T) {
	const rate = 288_000
	const n = 100
	slot := rate * 4 / 75
	sig := aistest.NewSignal(rate, slot*(n+1))
	for i := 0; i < n; i++ {
		sig.Add(aistest.Burst{Data: msg1, Start: slot/4 + i*slot, Offset: 25000, Amplitude: 0.05})
	}
	// Weaker than TestWeakSignal: about half of these fail their CRC.
	sig.AddNoise(0.05, rand.New(rand.NewSource(11)))
	iq := sig.U8()

	count := func(repair bool) (frames, repaired int) {
		r, _ := demod.NewReceiver(rate)
		r.SetRepair(repair)
		r.OnFrame = func(f demod.Frame) {
			if f.Channel != 'B' || !bytes.Equal(f.Data, msg1) {
				t.Fatalf("decoded a frame that was never sent (repaired: %v): %x", f.Repaired, f.Data)
			}
			frames++
			if f.Repaired {
				repaired++
			}
		}
		r.ProcessU8(iq)
		r.Flush()
		return
	}
	without, none := count(false)
	with, repaired := count(true)
	t.Logf("%d of %d decoded without repair, %d with (%d of them repaired)", without, n, with, repaired)
	if none != 0 {
		t.Errorf("%d frames marked repaired with repair off", none)
	}
	if with < without+n/10 || repaired == 0 {
		t.Errorf("repair added only %d frames", with-without)
	}
}

func TestCorruptedBurstDropped(t *testing.T) {
	const rate = 288_000
	sig := aistest.NewSignal(rate, rate/10)
	sig.Add(aistest.Burst{Data: msg1, Start: rate / 100, Offset: 25000, Amplitude: 0.3, FlipBit: 100})
	expect(t, receive(t, rate, sig.U8()))
}

func TestNoiseOnly(t *testing.T) {
	const rate = 288_000
	sig := aistest.NewSignal(rate, rate*5)
	sig.AddNoise(0.1, rand.New(rand.NewSource(4)))
	expect(t, receive(t, rate, sig.U8()))
}

// TestNoiseOnlyAtLength runs two channel-minutes of noise through the
// receiver with everything switched on. Noise does occasionally pass the
// CRC and the length check, more so with error correction; what stops it
// is that the receiver can tell nothing was being transmitted.
func TestNoiseOnlyAtLength(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	const rate = 288_000
	r, _ := demod.NewReceiver(rate)
	r.OnFrame = func(f demod.Frame) {
		t.Errorf("decoded a type %d message from noise (repaired: %v, signal %+v)", f.Data[0]>>2, f.Repaired, f.Signal)
	}
	rng := rand.New(rand.NewSource(12))
	for second := 0; second < 60; second++ {
		sig := aistest.NewSignal(rate, rate)
		sig.AddNoise(0.1, rng)
		r.ProcessU8(sig.U8())
	}
	r.Flush()
}

func TestSampleRateValidation(t *testing.T) {
	for _, rate := range []int{0, 48_000, 250_000, 1_600_000} {
		if _, err := demod.NewReceiver(rate); err == nil {
			t.Errorf("rate %d accepted", rate)
		}
	}
}

func BenchmarkReceiver(b *testing.B) {
	const rate = demod.DefaultSampleRate
	sig := aistest.NewSignal(rate, rate)
	sig.AddNoise(0.1, rand.New(rand.NewSource(5)))
	iq := sig.U8()
	r, _ := demod.NewReceiver(rate)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r.ProcessU8(iq) // one second of signal per iteration
	}
}
