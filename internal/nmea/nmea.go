// Package nmea formats received AIS frames as NMEA 0183 AIVDM sentences.
package nmea

import (
	"strconv"
	"strings"
)

// MaxPayloadChars is the most armored payload characters put in a single
// sentence. Longer messages are split across several sentences. 56 matches
// what other receivers emit and keeps every sentence under the 82-character
// NMEA limit.
const MaxPayloadChars = 56

// Armor converts message bytes into the 6-bit ASCII "armoring" used in the
// payload field of AIVDM sentences. It returns the payload and the number of
// fill bits (0-5) that were added to complete the final character.
func Armor(data []byte) (payload string, fillBits int) {
	nbits := len(data) * 8
	nchars := (nbits + 5) / 6
	fillBits = nchars*6 - nbits
	var sb strings.Builder
	sb.Grow(nchars)
	for i := 0; i < nchars; i++ {
		var v byte
		for j := 0; j < 6; j++ {
			bit := i*6 + j
			v <<= 1
			if bit < nbits {
				v |= data[bit/8] >> (7 - bit%8) & 1
			}
		}
		// Values 0-39 map to '0'..'W', 40-63 to '`'..'w'.
		if v < 40 {
			sb.WriteByte(v + 48)
		} else {
			sb.WriteByte(v + 56)
		}
	}
	return sb.String(), fillBits
}

// Checksum is the NMEA checksum: the XOR of every character between the
// leading '!' and the '*'.
func Checksum(body string) byte {
	var c byte
	for i := 0; i < len(body); i++ {
		c ^= body[i]
	}
	return c
}

// Encoder produces AIVDM sentences. It keeps the sequence counter used to
// tie the parts of a multi-sentence message together, so use one Encoder per
// output stream. It is not safe for concurrent use.
type Encoder struct {
	seq int
}

// Encode returns the sentence(s), without line endings, for one AIS message.
// channel is 'A' or 'B'.
func (e *Encoder) Encode(data []byte, channel byte) []string {
	payload, fill := Armor(data)
	total := (len(payload) + MaxPayloadChars - 1) / MaxPayloadChars
	if total == 0 {
		total = 1
	}
	seq := ""
	if total > 1 {
		seq = strconv.Itoa(e.seq)
		e.seq = (e.seq + 1) % 10
	}
	out := make([]string, 0, total)
	for i := 0; i < total; i++ {
		start := i * MaxPayloadChars
		end := min(start+MaxPayloadChars, len(payload))
		f := 0
		if i == total-1 {
			f = fill
		}
		body := "AIVDM," + strconv.Itoa(total) + "," + strconv.Itoa(i+1) + "," + seq + "," +
			string(channel) + "," + payload[start:end] + "," + strconv.Itoa(f)
		const hex = "0123456789ABCDEF"
		cs := Checksum(body)
		out = append(out, "!"+body+"*"+string([]byte{hex[cs>>4], hex[cs&15]}))
	}
	return out
}
