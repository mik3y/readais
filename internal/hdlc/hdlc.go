// Package hdlc implements the AIS link layer framing described in ITU-R
// M.1371: HDLC flags, bit stuffing and the CRC-16 frame check sequence.
//
// On the air an AIS burst looks like this (after NRZI decoding):
//
//	preamble   24 bits of alternating 0101...
//	start flag 01111110
//	data       the message, each byte sent least-significant bit first
//	FCS        CRC-16 of the data, low byte first, also LSB first
//	end flag   01111110
//
// Between the flags a 0 is inserted after every run of five 1s ("bit
// stuffing") so that the flag pattern can never appear inside the data.
package hdlc

const (
	// MinFrameBytes is the shortest frame worth checking: one byte of data
	// plus the two FCS bytes. Real AIS messages are far longer; the CRC does
	// the real validation.
	MinFrameBytes = 3
	// MaxFrameBits bounds a frame. The longest AIS transmission is five
	// slots of 256 bits.
	MaxFrameBits = 5 * 256
)

// CRC computes the HDLC frame check sequence (CRC-16/X-25: polynomial
// 0x1021 reflected, initial value 0xFFFF, final XOR 0xFFFF).
func CRC(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc ^= uint16(b)
		for i := 0; i < 8; i++ {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0x8408
			} else {
				crc >>= 1
			}
		}
	}
	return ^crc
}

// Deframer turns a stream of NRZI-decoded bits into validated frames.
type Deframer struct {
	// OnFrame is called with the data bytes (FCS removed) of every frame
	// whose CRC checks out. The slice is only valid during the call.
	OnFrame func(data []byte)

	inFrame bool
	ones    int    // length of the current run of 1 bits
	bits    []byte // frame bits collected so far, one per element
	scratch []byte
}

// Reset drops any partial frame, for example when the signal is lost.
func (d *Deframer) Reset() {
	d.inFrame = false
	d.ones = 0
	d.bits = d.bits[:0]
}

// Push feeds one bit (0 or 1).
func (d *Deframer) Push(bit byte) {
	if bit != 0 {
		d.ones++
		if d.ones >= 7 {
			// Seven 1s in a row is an abort; nothing valid contains it.
			d.inFrame = false
			return
		}
		if d.inFrame {
			d.bits = append(d.bits, 1)
		}
		return
	}

	ones := d.ones
	d.ones = 0
	switch {
	case ones == 6:
		// 0 111111 0: a flag. It closes the current frame and opens the
		// next. The frame buffer ends with the flag's leading 0 and six 1s.
		if d.inFrame && len(d.bits) >= 7 {
			d.finish(d.bits[:len(d.bits)-7])
		}
		d.inFrame = true
		d.bits = d.bits[:0]
	case ones == 5:
		// A stuffed 0: drop it.
	case d.inFrame:
		d.bits = append(d.bits, 0)
	}
	if len(d.bits) > MaxFrameBits+16+7 {
		d.inFrame = false
		d.bits = d.bits[:0]
	}
}

func (d *Deframer) finish(bits []byte) {
	if len(bits)%8 != 0 || len(bits) < MinFrameBytes*8 {
		return
	}
	buf := d.scratch[:0]
	for i := 0; i < len(bits); i += 8 {
		var b byte
		for j := 0; j < 8; j++ {
			b |= bits[i+j] << j // LSB first
		}
		buf = append(buf, b)
	}
	d.scratch = buf
	n := len(buf) - 2
	if CRC(buf[:n]) != uint16(buf[n])|uint16(buf[n+1])<<8 {
		return
	}
	if d.OnFrame != nil {
		d.OnFrame(buf[:n])
	}
}

// Encode builds the on-air bit sequence for a frame: preamble, start flag,
// stuffed data and FCS, end flag. The result is before NRZI encoding, one
// bit per element. It is the inverse of Deframer and exists for tests and
// signal generation.
func Encode(data []byte) []byte {
	var out []byte
	for i := 0; i < 24; i++ {
		out = append(out, byte(i&1))
	}
	flag := []byte{0, 1, 1, 1, 1, 1, 1, 0}
	out = append(out, flag...)

	crc := CRC(data)
	body := append(append([]byte{}, data...), byte(crc), byte(crc>>8))
	ones := 0
	for _, b := range body {
		for j := 0; j < 8; j++ {
			bit := b >> j & 1
			out = append(out, bit)
			if bit == 1 {
				ones++
				if ones == 5 {
					out = append(out, 0)
					ones = 0
				}
			} else {
				ones = 0
			}
		}
	}
	return append(out, flag...)
}
