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

	// Repair, if set, enables error correction. When a frame fails its
	// CRC, the Deframer flips each of the few decisions it was least sure
	// of in turn, looking for exactly one variant that passes. Each
	// passing variant is offered to Repair, which says whether to accept
	// it; this is the place to apply any other test of plausibility.
	// Confidence must be supplied through PushSoft.
	Repair func(data []byte) bool
	// OnFlag, if set, is called each time a flag is recognised: the
	// boundary where one frame ends and the next may begin.
	OnFlag func()

	// OnRepaired receives frames recovered that way, in place of OnFrame.
	//
	// A repaired frame is slightly less certain than one that passed as
	// received. Any 16-bit pattern passes the CRC once in 65,536 tries,
	// and repair makes a handful of tries per failed frame where there
	// was one before. Trying more, such as pairs of flips, recovers more
	// frames but soon produces wrong ones at a rate that shows.
	OnRepaired func(data []byte)

	inFrame bool
	ones    int    // length of the current run of 1 bits
	bits    []byte // frame bits collected so far, one per element
	scratch []byte

	// For repair: every bit since the opening flag as it arrived, stuffed
	// bits included, and how confident each decision was.
	raw  []byte
	conf []float32
	work []byte
}

// Start puts the Deframer in the state it has just after a flag, ready to
// collect a frame. It is for a decoder that learns of a flag by other
// means than through Push.
func (d *Deframer) Start() {
	d.Reset()
	d.inFrame = true
	d.raw, d.conf = d.raw[:0], d.conf[:0]
}

// Reset drops any partial frame, for example when the signal is lost.
func (d *Deframer) Reset() {
	d.inFrame = false
	d.ones = 0
	d.bits = d.bits[:0]
}

// PushSoft feeds one bit together with a measure of how reliable the
// decision behind it was: the distance of the sample from the slicing
// threshold. Only the order of confidences matters, not their scale.
//
// The bit is the NRZI-decoded one, which compares two consecutive samples;
// confidence belongs to the newer of them. A sample decided wrongly
// therefore corrupts this bit and the next, and that pair is what repair
// flips.
func (d *Deframer) PushSoft(bit byte, confidence float32) {
	if d.Repair != nil && d.inFrame {
		d.raw = append(d.raw, bit)
		d.conf = append(d.conf, confidence)
	}
	d.Push(bit)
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
			if !d.finish(d.bits[:len(d.bits)-7]) && d.Repair != nil && len(d.raw) > 8 {
				// raw ends with the whole closing flag.
				d.repair(len(d.raw) - 8)
			}
		}
		d.inFrame = true
		d.bits = d.bits[:0]
		d.raw, d.conf = d.raw[:0], d.conf[:0]
		if d.OnFlag != nil {
			d.OnFlag()
		}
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

// finish checks a complete frame and reports whether it was valid.
func (d *Deframer) finish(bits []byte) bool {
	data, ok := d.check(bits)
	if ok && d.OnFrame != nil {
		d.OnFrame(data)
	}
	return ok
}

// check packs destuffed frame bits into bytes and verifies the CRC. It
// returns the data bytes without the FCS.
func (d *Deframer) check(bits []byte) ([]byte, bool) {
	if len(bits)%8 != 0 || len(bits) < MinFrameBytes*8 {
		return nil, false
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
		return nil, false
	}
	return buf[:n], true
}

const (
	// repairWeakest is how many of the least confident decisions are
	// candidates for flipping. Most of the benefit comes from the first
	// two or three.
	repairWeakest = 4
	// repairMinBits is the shortest frame, in raw bits, worth repairing.
	repairMinBits = 40 + 16
)

// repair looks for the one variant of a failed frame that passes. The
// frame is the first n elements of d.raw. A flipped bit can create or
// remove a stuffed bit, so each variant is destuffed afresh.
func (d *Deframer) repair(n int) {
	if n < repairMinBits {
		return
	}
	// The weakest decisions, weakest first. The last raw bit is left out
	// because its pair would be the first bit of the closing flag.
	var weak [repairWeakest]int
	count := 0
	for i := 0; i < n-1; i++ {
		j := count
		for j > 0 && d.conf[i] < d.conf[weak[j-1]] {
			j--
		}
		if j >= repairWeakest {
			continue
		}
		count = min(count+1, repairWeakest)
		copy(weak[j+1:count], weak[j:count-1])
		weak[j] = i
	}

	var found []byte
	matches := 0
	for _, i := range weak[:count] {
		// One wrong sample corrupts the bit it ends and the bit it starts.
		d.raw[i] ^= 1
		d.raw[i+1] ^= 1
		if bits, ok := destuff(d.raw[:n], d.work[:0]); ok {
			d.work = bits
			if data, ok := d.check(bits); ok && d.Repair(data) {
				matches++
				found = append(found[:0], data...)
			}
		}
		d.raw[i] ^= 1
		d.raw[i+1] ^= 1
	}
	// More than one way to make the frame valid means none can be trusted.
	if matches == 1 && d.OnRepaired != nil {
		d.OnRepaired(found)
	}
}

// destuff removes the stuffed 0 after every run of five 1s, appending the
// result to out. It fails if the bits contain a longer run, which cannot
// occur inside a frame.
func destuff(raw, out []byte) ([]byte, bool) {
	ones := 0
	for _, bit := range raw {
		if bit != 0 {
			if ones++; ones > 5 {
				return nil, false
			}
			out = append(out, 1)
			continue
		}
		if ones < 5 {
			out = append(out, 0)
		}
		ones = 0
	}
	return out, true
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
