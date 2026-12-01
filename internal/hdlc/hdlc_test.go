package hdlc

import (
	"bytes"
	"testing"
)

func TestCRCCheckValue(t *testing.T) {
	// The standard check value for CRC-16/X-25.
	if got := CRC([]byte("123456789")); got != 0x906E {
		t.Fatalf("CRC = %#04x, want 0x906e", got)
	}
}

func deframe(bits []byte) [][]byte {
	var frames [][]byte
	d := Deframer{OnFrame: func(b []byte) { frames = append(frames, bytes.Clone(b)) }}
	for _, b := range bits {
		d.Push(b)
	}
	return frames
}

func TestRoundTrip(t *testing.T) {
	cases := map[string][]byte{
		"plain":       {0x04, 0x12, 0x34, 0x56, 0x78},
		"needs stuff": {0xFF, 0xFF, 0xFF, 0x7E, 0x7E, 0xFF},
		"zeros":       make([]byte, 21),
		"five slots":  bytes.Repeat([]byte{0xA5, 0xFF}, 78),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			frames := deframe(Encode(data))
			if len(frames) != 1 || !bytes.Equal(frames[0], data) {
				t.Fatalf("got %x, want one frame %x", frames, data)
			}
		})
	}
}

func TestStuffing(t *testing.T) {
	// Between the flags there must never be six 1s in a row.
	bits := Encode(bytes.Repeat([]byte{0xFF}, 8))
	body := bits[24+8 : len(bits)-8]
	run := 0
	for _, b := range body {
		if b == 1 {
			run++
			if run > 5 {
				t.Fatal("six consecutive 1s inside a frame")
			}
		} else {
			run = 0
		}
	}
}

func TestBackToBackFrames(t *testing.T) {
	a, b := []byte{1, 2, 3, 4}, []byte{5, 6, 7, 8, 9}
	bits := append(Encode(a), Encode(b)...)
	frames := deframe(bits)
	if len(frames) != 2 || !bytes.Equal(frames[0], a) || !bytes.Equal(frames[1], b) {
		t.Fatalf("got %x", frames)
	}
}

func TestCorruptionRejected(t *testing.T) {
	data := []byte{0x04, 0x12, 0x34, 0x56, 0x78, 0x9A}
	clean := Encode(data)
	// Flip every bit of the body in turn; no corrupted frame may be
	// delivered as if it were the original.
	for i := 32; i < len(clean)-8; i++ {
		bits := bytes.Clone(clean)
		bits[i] ^= 1
		for _, f := range deframe(bits) {
			if bytes.Equal(f, data) {
				t.Fatalf("flipping bit %d still produced the original frame", i)
			}
		}
	}
}

func TestAbortAndGarbage(t *testing.T) {
	data := []byte{9, 8, 7, 6, 5}
	var bits []byte
	bits = append(bits, 0, 1, 1, 1, 1, 1, 1, 0) // flag
	bits = append(bits, 1, 0, 1, 1, 0)          // partial frame
	bits = append(bits, 1, 1, 1, 1, 1, 1, 1, 1) // abort
	bits = append(bits, Encode(data)...)
	frames := deframe(bits)
	if len(frames) != 1 || !bytes.Equal(frames[0], data) {
		t.Fatalf("got %x", frames)
	}
}

// softFrame encodes data and returns the on-air bits with a confidence for
// each, as a demodulator would supply.
func softFrame(data []byte) (bits []byte, conf []float32) {
	bits = Encode(data)
	bits = append(bits, 0, 1) // something after the closing flag
	conf = make([]float32, len(bits))
	for i := range conf {
		conf[i] = 1
	}
	return bits, conf
}

// wrongSample simulates one sample decided wrongly: because each bit
// compares two samples, the bit ending at i and the one after both flip.
// The decision is marked as a doubtful one.
func wrongSample(bits []byte, conf []float32, i int, confidence float32) {
	bits[i] ^= 1
	bits[i+1] ^= 1
	conf[i] = confidence
}

func TestRepair(t *testing.T) {
	data := []byte("a frame of twenty-one")
	run := func(bits []byte, conf []float32, repair bool) (clean, repaired [][]byte) {
		d := Deframer{
			OnFrame:    func(f []byte) { clean = append(clean, bytes.Clone(f)) },
			OnRepaired: func(f []byte) { repaired = append(repaired, bytes.Clone(f)) },
		}
		if repair {
			d.Repair = func([]byte) bool { return true }
		}
		for i, b := range bits {
			d.PushSoft(b, conf[i])
		}
		return
	}
	// The frame's own bits start after the 24-bit preamble and the flag.
	const start = 32

	// An undamaged frame is delivered as usual, not as a repair.
	bits, conf := softFrame(data)
	if clean, repaired := run(bits, conf, true); len(clean) != 1 || len(repaired) != 0 || !bytes.Equal(clean[0], data) {
		t.Fatalf("undamaged: %d clean, %d repaired", len(clean), len(repaired))
	}

	// One wrong sample, anywhere in the frame, is put right.
	for _, at := range []int{start, start + 1, start + 57, start + 100, len(bits) - 13} {
		bits, conf = softFrame(data)
		wrongSample(bits, conf, at, 0.1)
		clean, repaired := run(bits, conf, true)
		if len(clean) != 0 || len(repaired) != 1 || !bytes.Equal(repaired[0], data) {
			t.Errorf("wrong sample at %d: %d clean, %d repaired", at, len(clean), len(repaired))
		}
		// With repair off the frame is simply lost.
		if clean, repaired := run(bits, conf, false); len(clean)+len(repaired) != 0 {
			t.Errorf("wrong sample at %d: delivered with repair off", at)
		}
	}

	// It need not be the single weakest decision, only among the weakest.
	bits, conf = softFrame(data)
	wrongSample(bits, conf, start+40, 0.3)
	conf[start+10], conf[start+90] = 0.1, 0.2 // doubtful but right
	if _, repaired := run(bits, conf, true); len(repaired) != 1 || !bytes.Equal(repaired[0], data) {
		t.Errorf("error at the third weakest decision was not repaired")
	}

	// An error where the decoder was confident is beyond repair, as are
	// two errors.
	bits, conf = softFrame(data)
	wrongSample(bits, conf, start+40, 1)
	for i := 0; i < 6; i++ {
		conf[start+60+i] = 0.1
	}
	if clean, repaired := run(bits, conf, true); len(clean)+len(repaired) != 0 {
		t.Error("an error among confident decisions was repaired")
	}
	bits, conf = softFrame(data)
	wrongSample(bits, conf, start+40, 0.1)
	wrongSample(bits, conf, start+80, 0.1)
	if clean, repaired := run(bits, conf, true); len(clean)+len(repaired) != 0 {
		t.Error("two errors were repaired")
	}

	// The Repair function can veto.
	bits, conf = softFrame(data)
	wrongSample(bits, conf, start+40, 0.1)
	d := Deframer{Repair: func([]byte) bool { return false }}
	d.OnRepaired = func([]byte) { t.Error("a vetoed repair was delivered") }
	for i, b := range bits {
		d.PushSoft(b, conf[i])
	}
}

func TestRepairAcrossStuffing(t *testing.T) {
	// Five 1s in a row are followed by a stuffed 0. A wrong sample there
	// changes where the stuffing falls, so the repaired bits have to be
	// destuffed again from scratch.
	data := []byte{0x1F, 0xF8, 0x3E, 0x7C, 0xFF, 0x00, 0x1F, 0xAA, 0x55}
	clean, _ := softFrame(data)
	for at := 32; at < len(clean)-11; at++ {
		bits, conf := softFrame(data)
		wrongSample(bits, conf, at, 0.1)
		var got []byte
		d := Deframer{Repair: func([]byte) bool { return true }}
		d.OnFrame = func(f []byte) { got = bytes.Clone(f) }
		d.OnRepaired = func(f []byte) { got = bytes.Clone(f) }
		for i, b := range bits {
			d.PushSoft(b, conf[i])
		}
		// A wrong sample can also happen to make a flag or an abort in
		// the middle of the frame, which ends it early; those are lost.
		// But whatever is delivered must be the original.
		if got != nil && !bytes.Equal(got, data) {
			t.Fatalf("wrong sample at %d: repaired to %x", at, got)
		}
	}
}

func TestOnFlagAndStart(t *testing.T) {
	data := []byte("some frame data")
	bits := Encode(data)

	// OnFlag fires at the start flag and again at the end flag.
	var flags []int
	var d Deframer
	pos := 0
	d.OnFlag = func() { flags = append(flags, pos) }
	for pos = range bits {
		d.Push(bits[pos])
	}
	if len(flags) != 2 || flags[0] != 31 || flags[1] != len(bits)-1 {
		t.Errorf("flags seen at %v, want [31 %d]", flags, len(bits)-1)
	}

	// A decoder told where the flag was, instead of seeing it, gets the
	// frame all the same.
	var got []byte
	started := Deframer{OnFrame: func(f []byte) { got = bytes.Clone(f) }}
	started.Start()
	for _, b := range bits[32:] {
		started.Push(b)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("after Start: got %q", got)
	}
}
