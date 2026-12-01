package nmea_test

import (
	"bytes"
	"strings"
	"testing"

	ais "github.com/BertoldVdb/go-ais"
	"github.com/BertoldVdb/go-ais/aisnmea"

	"github.com/mik3y/readais/internal/aistest"
	"github.com/mik3y/readais/internal/nmea"
)

// Sentences seen in the wild (from the gpsd AIVDM documentation).
const (
	type1  = "!AIVDM,1,1,,B,177KQJ5000G?tO`K>RA1wUbN0TKH,0*5C"
	type5a = "!AIVDM,2,1,3,B,55P5TL01VIaAL@7WKO@mBplU@<PDhh000000001S;AJ::4A80?4i@E53,0*3E"
	type5b = "!AIVDM,2,2,3,B,1@0000000000000,2*55"
)

func field(sentence string, n int) string {
	return strings.Split(strings.Split(sentence, "*")[0], ",")[n]
}

func TestArmor(t *testing.T) {
	want := field(type1, 5)
	data := aistest.Dearmor(want, 0)
	if len(data) != 21 {
		t.Fatalf("type 1 message is %d bytes, want 21", len(data))
	}
	got, fill := nmea.Armor(data)
	if got != want || fill != 0 {
		t.Fatalf("Armor = %q fill %d, want %q fill 0", got, fill, want)
	}
}

func TestEncodeSingle(t *testing.T) {
	var e nmea.Encoder
	got := e.Encode(aistest.Dearmor(field(type1, 5), 0), 'B')
	if len(got) != 1 || got[0] != type1 {
		t.Fatalf("got %q, want %q", got, type1)
	}
}

func TestEncodeMultipart(t *testing.T) {
	// A type 5 message is 424 bits: 71 payload characters with 2 fill bits.
	payload := field(type5a, 5) + field(type5b, 5)
	data := aistest.Dearmor(payload, 2)
	if len(data) != 53 {
		t.Fatalf("type 5 message is %d bytes, want 53", len(data))
	}
	e := nmea.Encoder{}
	got := e.Encode(data, 'B')
	if len(got) != 2 {
		t.Fatalf("got %d sentences, want 2: %q", len(got), got)
	}
	if field(got[0], 5)+field(got[1], 5) != payload {
		t.Errorf("payload changed: %q", got)
	}
	if field(got[0], 1) != "2" || field(got[0], 2) != "1" || field(got[1], 2) != "2" {
		t.Errorf("bad fragment numbering: %q", got)
	}
	if field(got[0], 3) != "0" || field(got[1], 3) != "0" {
		t.Errorf("parts should share sequence id 0: %q", got)
	}
	if field(got[0], 6) != "0" || field(got[1], 6) != "2" {
		t.Errorf("fill bits belong on the last sentence only: %q", got)
	}
	for _, s := range got {
		if len(s) > 80 { // 82 including CR LF
			t.Errorf("sentence too long (%d): %q", len(s), s)
		}
	}
	// The next multipart message gets the next sequence id.
	if next := e.Encode(data, 'A'); field(next[0], 3) != "1" || field(next[0], 4) != "A" {
		t.Errorf("second message: %q", next)
	}
}

// TestAgainstGoAIS checks that an independent implementation reads our
// sentences back to the same message.
func TestAgainstGoAIS(t *testing.T) {
	codec := aisnmea.NMEACodecNew(ais.CodecNew(false, false))
	var e nmea.Encoder
	for _, tc := range []struct {
		payload string
		fill    int
		msgType uint8
		mmsi    uint32
	}{
		{field(type1, 5), 0, 1, 477553000},
		{field(type5a, 5) + field(type5b, 5), 2, 5, 369190000},
	} {
		data := aistest.Dearmor(tc.payload, tc.fill)
		var pkt *aisnmea.VdmPacket
		for _, s := range e.Encode(data, 'A') {
			var err error
			if pkt, err = codec.ParseSentence(s); err != nil {
				t.Fatalf("go-ais rejected %q: %v", s, err)
			}
		}
		if pkt == nil || pkt.Packet == nil {
			t.Fatalf("type %d: go-ais did not decode the message", tc.msgType)
		}
		h := pkt.Packet.GetHeader()
		if h.MessageID != tc.msgType || h.UserID != tc.mmsi {
			t.Errorf("decoded type %d mmsi %d, want type %d mmsi %d", h.MessageID, h.UserID, tc.msgType, tc.mmsi)
		}
		// go-ais holds the payload one bit per byte.
		var bits []byte
		for _, b := range data {
			for i := 7; i >= 0; i-- {
				bits = append(bits, b>>i&1)
			}
		}
		if !bytes.Equal(pkt.Payload, bits) {
			t.Errorf("type %d: payload bits differ after the round trip", tc.msgType)
		}
	}
}
