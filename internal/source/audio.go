// Package source provides the sample inputs readais can decode from.
package source

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// AudioFormat describes a stream of FM discriminator audio, such as the
// output of rtl_fm or a recording made from a scanner's discriminator tap.
type AudioFormat struct {
	Rate     int // samples per second
	Channels int // 1 or 2
	Bits     int // 8 (unsigned) or 16 (signed little-endian)
}

// RawAudio is the format produced by "rtl_fm -s 48k": mono signed 16-bit.
var RawAudio = AudioFormat{Rate: 48000, Channels: 1, Bits: 16}

// AudioReader reads PCM audio as float32 samples, one slice per channel.
type AudioReader struct {
	Format AudioFormat
	r      io.Reader
	buf    []byte
}

// NewRawAudioReader reads headerless PCM in the given format.
func NewRawAudioReader(r io.Reader, f AudioFormat) (*AudioReader, error) {
	if f.Channels != 1 && f.Channels != 2 {
		return nil, fmt.Errorf("unsupported channel count %d", f.Channels)
	}
	if f.Bits != 8 && f.Bits != 16 {
		return nil, fmt.Errorf("unsupported sample size %d bits", f.Bits)
	}
	return &AudioReader{Format: f, r: r}, nil
}

// NewWAVReader reads the header of a PCM WAV file and returns a reader
// positioned at its samples.
func NewWAVReader(r io.Reader) (*AudioReader, error) {
	br := bufio.NewReader(r)
	var riff [12]byte
	if _, err := io.ReadFull(br, riff[:]); err != nil {
		return nil, fmt.Errorf("reading WAV header: %w", err)
	}
	if string(riff[0:4]) != "RIFF" || string(riff[8:12]) != "WAVE" {
		return nil, errors.New("not a WAV file")
	}
	var f AudioFormat
	for {
		var hdr [8]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			return nil, fmt.Errorf("reading WAV chunk: %w", err)
		}
		size := int(binary.LittleEndian.Uint32(hdr[4:]))
		switch string(hdr[0:4]) {
		case "fmt ":
			if size < 16 {
				return nil, errors.New("short WAV fmt chunk")
			}
			body := make([]byte, size+size%2)
			if _, err := io.ReadFull(br, body); err != nil {
				return nil, fmt.Errorf("reading WAV fmt chunk: %w", err)
			}
			if tag := binary.LittleEndian.Uint16(body[0:]); tag != 1 {
				return nil, fmt.Errorf("unsupported WAV encoding %d (want PCM)", tag)
			}
			f.Channels = int(binary.LittleEndian.Uint16(body[2:]))
			f.Rate = int(binary.LittleEndian.Uint32(body[4:]))
			f.Bits = int(binary.LittleEndian.Uint16(body[14:]))
		case "data":
			if f.Rate == 0 {
				return nil, errors.New("WAV data chunk before fmt chunk")
			}
			return NewRawAudioReader(br, f)
		default:
			if _, err := br.Discard(size + size%2); err != nil {
				return nil, fmt.Errorf("skipping WAV chunk: %w", err)
			}
		}
	}
}

// Read returns up to max frames. The result has one slice per channel and
// is only valid until the next call. It returns io.EOF when the input ends.
func (a *AudioReader) Read(max int, out [][]float32) ([][]float32, error) {
	frameSize := a.Format.Channels * a.Format.Bits / 8
	if cap(a.buf) < max*frameSize {
		a.buf = make([]byte, max*frameSize)
	}
	n, err := io.ReadFull(a.r, a.buf[:max*frameSize])
	if err == io.ErrUnexpectedEOF {
		err = nil // a short final block; EOF comes on the next call
	}
	if n < frameSize && err == nil {
		err = io.EOF
	}
	if err != nil {
		return nil, err
	}
	for len(out) < a.Format.Channels {
		out = append(out, nil)
	}
	out = out[:a.Format.Channels]
	for c := range out {
		out[c] = out[c][:0]
	}
	buf := a.buf[:n-n%frameSize]
	for i := 0; i < len(buf); {
		for c := range out {
			if a.Format.Bits == 8 {
				out[c] = append(out[c], (float32(buf[i])-128)/128)
				i++
			} else {
				out[c] = append(out[c], float32(int16(binary.LittleEndian.Uint16(buf[i:])))/32768)
				i += 2
			}
		}
	}
	return out, nil
}
