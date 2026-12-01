// Package decode turns the bytes of an AIS message into its fields, using
// github.com/BertoldVdb/go-ais for the message definitions.
package decode

import (
	"bytes"
	"encoding/json"
	"time"

	ais "github.com/BertoldVdb/go-ais"
)

// Record is one received message as written in JSON output.
type Record struct {
	// Time is when the message was received.
	Time time.Time `json:"time"`
	// Channel is "A" (161.975 MHz) or "B" (162.025 MHz).
	Channel string `json:"channel"`
	// Type is the AIS message type, 1 to 27.
	Type int `json:"type"`
	// MMSI identifies the station that sent the message.
	MMSI uint32 `json:"mmsi"`
	// NMEA holds the same message as AIVDM sentences.
	NMEA []string `json:"nmea"`
	// Repaired is true when the message failed its checksum as received
	// and was recovered by correcting a single doubtful bit decision.
	// Such messages are very likely right, but slightly less certain
	// than the rest.
	Repaired bool `json:"repaired,omitempty"`
	// Signal describes the radio signal the message arrived on. It is
	// absent for messages decoded from audio.
	Signal *Signal `json:"signal,omitempty"`
	// Message holds the decoded fields, named as in go-ais. It is absent
	// when the message passed its checksum but could not be decoded, for
	// example because it is shorter than its type requires.
	Message ais.Packet `json:"message,omitempty"`
}

// Signal is the signal quality of one message. Values are rounded to the
// precision they are good for.
type Signal struct {
	// Level is the power of the transmission in dBFS: decibels relative
	// to the strongest signal the tuner can represent.
	Level float64 `json:"level"`
	// Noise is the power in the channel between transmissions, in dBFS.
	Noise float64 `json:"noise"`
	// SNR is the signal-to-noise ratio in dB: Level minus Noise.
	SNR float64 `json:"snr"`
	// FreqError is how far off the channel frequency the transmission
	// appeared, in Hz. Most of it is usually the tuner's own error.
	FreqError float64 `json:"freq_error"`
}

// Decoder decodes messages. It is safe for concurrent use.
type Decoder struct {
	codec *ais.Codec
}

// NewDecoder returns a ready decoder.
func NewDecoder() *Decoder {
	// Be lenient about two common deviations seen on the air: short
	// acknowledgements and type 5 messages missing their final spare bits.
	codec := ais.CodecNew(true, true)
	codec.DropSpace = true
	return &Decoder{codec: codec}
}

// Header returns the message type and sender, which sit in the first 38
// bits of every AIS message.
func Header(data []byte) (msgType int, mmsi uint32) {
	if len(data) < 5 {
		return 0, 0
	}
	// 6 bits of type, 2 bits of repeat indicator, then 30 bits of MMSI.
	msgType = int(data[0] >> 2)
	mmsi = (uint32(data[1])<<24 | uint32(data[2])<<16 | uint32(data[3])<<8 | uint32(data[4])) >> 2
	return msgType, mmsi
}

// Decode returns the fields of a message, or nil if it cannot be decoded.
func (d *Decoder) Decode(data []byte) (packet ais.Packet) {
	// The input is whatever came off the radio. Should the codec ever
	// trip over a message, lose that message rather than the receiver.
	defer func() {
		if recover() != nil {
			packet = nil
		}
	}()
	// go-ais wants one bit per byte.
	bits := make([]byte, 0, len(data)*8)
	for _, b := range data {
		for i := 7; i >= 0; i-- {
			bits = append(bits, b>>i&1)
		}
	}
	return d.codec.DecodePacket(bits)
}

// JSON returns rec as a single line of JSON, without a line ending.
func JSON(rec Record) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// AIVDM payloads are full of '<' and '>', which need no escaping here.
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		// A field JSON cannot express (such as a NaN). Keep the envelope.
		buf.Reset()
		rec.Message = nil
		enc.Encode(rec)
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}
