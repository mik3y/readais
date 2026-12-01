package source

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
)

func wav(channels, bits int, extraChunk bool, data []byte) []byte {
	var b bytes.Buffer
	le := func(v any) { binary.Write(&b, binary.LittleEndian, v) }
	b.WriteString("RIFF")
	le(uint32(0))
	b.WriteString("WAVE")
	if extraChunk {
		b.WriteString("LIST")
		le(uint32(3))
		b.Write([]byte{1, 2, 3, 0}) // odd-sized chunk plus pad byte
	}
	b.WriteString("fmt ")
	le(uint32(16))
	le(uint16(1))
	le(uint16(channels))
	le(uint32(48000))
	le(uint32(48000 * channels * bits / 8))
	le(uint16(channels * bits / 8))
	le(uint16(bits))
	b.WriteString("data")
	le(uint32(len(data)))
	b.Write(data)
	return b.Bytes()
}

func readAll(t *testing.T, a *AudioReader) [][]float32 {
	t.Helper()
	all := make([][]float32, a.Format.Channels)
	var block [][]float32
	for {
		var err error
		block, err = a.Read(3, block)
		if err == io.EOF {
			return all
		}
		if err != nil {
			t.Fatal(err)
		}
		for i := range block {
			all[i] = append(all[i], block[i]...)
		}
	}
}

func TestWAVStereo16(t *testing.T) {
	data := []byte{0, 0x40, 0, 0xC0, 0xFF, 0x7F, 0, 0x80, 0, 0, 0, 0x40, 0, 0x20, 0, 0x10, 0x99}
	a, err := NewWAVReader(bytes.NewReader(wav(2, 16, true, data)))
	if err != nil {
		t.Fatal(err)
	}
	if a.Format != (AudioFormat{Rate: 48000, Channels: 2, Bits: 16}) {
		t.Fatalf("format %+v", a.Format)
	}
	got := readAll(t, a)
	// The trailing partial frame (0x99) is ignored.
	wantL := []float32{0.5, 32767.0 / 32768, 0, 0.25}
	wantR := []float32{-0.5, -1, 0.5, 0.125}
	for i := range wantL {
		if len(got[0]) != 4 || got[0][i] != wantL[i] || got[1][i] != wantR[i] {
			t.Fatalf("got %v, want %v / %v", got, wantL, wantR)
		}
	}
}

func TestWAVMono8(t *testing.T) {
	a, err := NewWAVReader(bytes.NewReader(wav(1, 8, false, []byte{128, 0, 192, 255})))
	if err != nil {
		t.Fatal(err)
	}
	got := readAll(t, a)[0]
	want := []float32{0, -1, 0.5, 127.0 / 128}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestBadInput(t *testing.T) {
	if _, err := NewWAVReader(bytes.NewReader([]byte("not a wav file at all"))); err == nil {
		t.Error("garbage accepted as WAV")
	}
	if _, err := NewWAVReader(bytes.NewReader(wav(1, 16, false, nil)[:20])); err == nil {
		t.Error("truncated WAV accepted")
	}
	if _, err := NewRawAudioReader(nil, AudioFormat{Rate: 48000, Channels: 3, Bits: 16}); err == nil {
		t.Error("3 channels accepted")
	}
}
