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
