package demod

import (
	"testing"

	"github.com/mik3y/readais/internal/aistest"
)

func TestPlausible(t *testing.T) {
	// frame returns a message of the given type and length.
	frame := func(msgType, bits int) []byte {
		data := make([]byte, bits/8)
		data[0] = byte(msgType << 2)
		return data
	}
	for _, tc := range []struct {
		msgType, bits int
		want          bool
	}{
		{1, 168, true},
		{1, 160, false},
		{1, 176, false},
		{5, 424, true},
		{5, 168, false},
		{18, 168, true},
		{24, 160, true}, // part A
		{24, 168, true}, // part B
		{24, 176, false},
		{21, 272, true},
		{21, 360, true},
		{21, 368, false},
		{27, 96, true},
		{8, 56, true},    // an empty binary broadcast
		{8, 1008, true},  // a five-slot one
		{8, 1016, false}, // longer than can be sent
		{26, 1064, true}, // the longest message there is
		{15, 112, true},  // 110 bits, padded to whole bytes
		{0, 168, false},  // no such type
		{28, 168, false}, // no such type
		{63, 168, false}, // no such type
	} {
		if got := plausible(frame(tc.msgType, tc.bits)); got != tc.want {
			t.Errorf("type %d, %d bits: plausible = %v, want %v", tc.msgType, tc.bits, got, tc.want)
		}
	}
	if plausible(nil) {
		t.Error("an empty frame is plausible")
	}

	// Real messages pass.
	for _, m := range []struct {
		payload string
		fill    int
	}{
		{"177KQJ5000G?tO`K>RA1wUbN0TKH", 0},
		{"55P5TL01VIaAL@7WKO@mBplU@<PDhh000000001S;AJ::4A80?4i@E531@0000000000000", 2},
		{"B52K>;h00Fc>jpUlNV@ikwpUoP06", 0},
		{"H42O55i18tMET00000000000000", 2},
		{"H42O55lti4hhhilD3nink000?050", 0},
		{"403OviQuMGCqWrRO9>E6fE700@GO", 0},
	} {
		if !plausible(aistest.Dearmor(m.payload, m.fill)) {
			t.Errorf("real message %s rejected", m.payload)
		}
	}
}
