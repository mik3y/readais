package track_test

import (
	"math"
	"testing"
	"time"

	ais "github.com/BertoldVdb/go-ais"

	"github.com/mik3y/readais/internal/aistest"
	"github.com/mik3y/readais/internal/decode"
	"github.com/mik3y/readais/internal/track"
)

var (
	t0      = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	decoder = decode.NewDecoder()
)

// feed runs an AIVDM payload through the decoder and into the table, as the
// program does with messages off the air.
func feed(tb *track.Table, at time.Time, channel byte, payload string, fill int) {
	data := aistest.Dearmor(payload, fill)
	msgType, mmsi := decode.Header(data)
	tb.Update(at, channel, msgType, mmsi, decoder.Decode(data), nil)
}

// only returns the single vessel with the given MMSI.
func only(t *testing.T, tb *track.Table, mmsi uint32) track.Vessel {
	t.Helper()
	for _, v := range tb.Snapshot() {
		if v.MMSI == mmsi {
			return v
		}
	}
	t.Fatalf("MMSI %d is not in the table", mmsi)
	return track.Vessel{}
}

// The payloads below are the worked examples from the gpsd AIVDM
// documentation.

func TestClassAPosition(t *testing.T) {
	tb := track.NewTable()
	feed(tb, t0, 'B', "177KQJ5000G?tO`K>RA1wUbN0TKH", 0)
	v := only(t, tb, 477553000)

	if v.Kind != track.ClassA || v.TypeName() != "Ship" || v.StatusName() != "Moored" {
		t.Errorf("got kind %d, type %q, status %q", v.Kind, v.TypeName(), v.StatusName())
	}
	if !v.HasPosition || math.Abs(v.Lat-47.5828) > 1e-4 || math.Abs(v.Lon+122.3458) > 1e-4 {
		t.Errorf("got position %v, %v (has %v)", v.Lat, v.Lon, v.HasPosition)
	}
	if !v.HasSOG || v.SOG != 0 || !v.HasCOG || v.COG != 51 || !v.HasHeading || v.Heading != 181 {
		t.Errorf("got speed %v, course %v, heading %v", v.SOG, v.COG, v.Heading)
	}
	if v.Messages != 1 || v.LastType != 1 || v.Channel != 'B' || !v.FirstSeen.Equal(t0) {
		t.Errorf("bookkeeping is off: %+v", v)
	}
}

func TestStaticDataMergesWithPosition(t *testing.T) {
	// A class A ship sends its position and its description in different
	// messages, minutes apart. Give both the same MMSI to see them merge.
	tb := track.NewTable()
	codec := ais.CodecNew(false, false)
	pos := ais.PositionReport{Valid: true, NavigationalStatus: 0, Sog: 12.3, Cog: 204.5, TrueHeading: 203,
		Latitude: 33.72, Longitude: -118.26}
	pos.MessageID, pos.UserID = 1, 369190000
	posBits := codec.EncodePacket(pos)
	if posBits == nil {
		t.Fatal("could not encode the position report")
	}
	tb.Update(t0, 'A', 1, 369190000, codec.DecodePacket(posBits), nil)
	feed(tb, t0.Add(time.Minute), 'A', "55P5TL01VIaAL@7WKO@mBplU@<PDhh000000001S;AJ::4A80?4i@E531@0000000000000", 2)

	v := only(t, tb, 369190000)
	if v.Name != "MT.MITCHELL" || v.CallSign != "WDA9674" || v.Destination != "SEATTLE" || v.IMO != 6710932 {
		t.Errorf("static data: %+v", v)
	}
	if v.Length != 180 || v.Beam != 20 || v.Draught != 6 {
		t.Errorf("got %d x %d m, draught %v", v.Length, v.Beam, v.Draught)
	}
	if !v.HasETA || v.ETA.Month != 1 || v.ETA.Day != 2 || v.ETA.Hour != 8 {
		t.Errorf("got ETA %+v", v.ETA)
	}
	if v.TypeName() != "Other" { // ship type 99
		t.Errorf("got type %q", v.TypeName())
	}
	// The earlier position report is still there.
	if !v.HasPosition || v.SOG != 12.3 || v.StatusName() != "Under way" || !v.PositionAt.Equal(t0) {
		t.Errorf("position was lost: %+v", v)
	}
	if v.Messages != 2 || !v.LastSeen.Equal(t0.Add(time.Minute)) || !v.FirstSeen.Equal(t0) {
		t.Errorf("bookkeeping is off: %+v", v)
	}
}

func TestClassB(t *testing.T) {
	tb := track.NewTable()
	feed(tb, t0, 'A', "B52K>;h00Fc>jpUlNV@ikwpUoP06", 0)
	v := only(t, tb, 338087471)
	if v.Kind != track.ClassB || v.TypeName() != "Class B" {
		t.Errorf("got kind %d, type %q", v.Kind, v.TypeName())
	}
	// This transponder has no compass: heading is "not available".
	if v.HasHeading || !v.HasCOG || v.COG != 79.6 || v.SOG != 0.1 {
		t.Errorf("got heading %v (has %v), course %v, speed %v", v.Heading, v.HasHeading, v.COG, v.SOG)
	}
	if v.StatusName() != "" {
		t.Errorf("class B has no navigational status, got %q", v.StatusName())
	}

	// Type 24 comes in two parts: the name, then everything else.
	feed(tb, t0, 'A', "H42O55i18tMET00000000000000", 2)
	v = only(t, tb, 271041815)
	if v.Name != "PROGUY" || v.CallSign != "" {
		t.Errorf("after part A: %+v", v)
	}
	feed(tb, t0, 'B', "H42O55lti4hhhilD3nink000?050", 0)
	v = only(t, tb, 271041815)
	if v.Name != "PROGUY" || v.CallSign != "TC6163" || v.TypeName() != "Passenger" || v.Length != 15 || v.Beam != 5 {
		t.Errorf("after part B: %+v", v)
	}
}

func TestBaseStation(t *testing.T) {
	tb := track.NewTable()
	feed(tb, t0, 'A', "403OviQuMGCqWrRO9>E6fE700@GO", 0)
	v := only(t, tb, 3669702)
	if v.TypeName() != "Base station" || !v.HasPosition || math.Abs(v.Lat-36.8838) > 1e-4 {
		t.Errorf("got %+v", v)
	}
}

func TestNavAid(t *testing.T) {
	tb := track.NewTable()
	codec := ais.CodecNew(false, false)
	m := ais.AidsToNavigationReport{Valid: true, Type: 14, Name: "SF APPROACH LB SF", Latitude: 37.75, Longitude: -122.69}
	m.MessageID, m.UserID = 21, 993692001
	bits := codec.EncodePacket(m)
	if bits == nil {
		t.Fatal("could not encode the message")
	}
	tb.Update(t0, 'A', 21, 993692001, codec.DecodePacket(bits), nil)
	v := only(t, tb, 993692001)
	if v.TypeName() != "Nav aid" || v.Name != "SF APPROACH LB SF" || v.NavAidType != 14 || !v.HasPosition {
		t.Errorf("got %+v", v)
	}
}

func TestUnavailableValuesAreIgnored(t *testing.T) {
	// A transponder without a GPS fix reports 91 N, 181 E, 102.3 knots,
	// course 360 and heading 511. None of them are real.
	tb := track.NewTable()
	codec := ais.CodecNew(false, false)
	m := ais.PositionReport{Valid: true, NavigationalStatus: 15, Sog: 102.3, Cog: 360, TrueHeading: 511, Latitude: 91, Longitude: 181}
	m.MessageID, m.UserID = 1, 366000001
	tb.Update(t0, 'A', 1, 366000001, codec.DecodePacket(codec.EncodePacket(m)), nil)
	v := only(t, tb, 366000001)
	if v.HasPosition || v.HasSOG || v.HasCOG || v.HasHeading || v.HasNavStatus {
		t.Errorf("placeholder values were taken as real: %+v", v)
	}
}

func TestUndecodedMessageStillCounts(t *testing.T) {
	tb := track.NewTable()
	tb.Update(t0, 'A', 8, 2573555, nil, nil)   // a base station's binary broadcast
	tb.Update(t0, 'A', 8, 366123456, nil, nil) // a ship's
	if v := only(t, tb, 2573555); v.TypeName() != "Base station" || v.Messages != 1 {
		t.Errorf("got %+v", v)
	}
	if v := only(t, tb, 366123456); v.TypeName() != "" {
		t.Errorf("guessed type %q for a ship that has said nothing about itself", v.TypeName())
	}
}

func TestExpireAndStats(t *testing.T) {
	tb := track.NewTable()
	feed(tb, t0, 'A', "177KQJ5000G?tO`K>RA1wUbN0TKH", 0)
	feed(tb, t0.Add(30*time.Second), 'B', "B52K>;h00Fc>jpUlNV@ikwpUoP06", 0)
	feed(tb, t0.Add(90*time.Second), 'B', "B52K>;h00Fc>jpUlNV@ikwpUoP06", 0)

	now := t0.Add(100 * time.Second)
	if s := tb.Stats(now); s.Messages != 3 || s.ChannelA != 1 || s.ChannelB != 2 || s.PerMinute != 1 {
		t.Errorf("got stats %+v", s)
	}
	tb.Expire(now, 95*time.Second)
	if got := tb.Snapshot(); len(got) != 1 || got[0].MMSI != 338087471 {
		t.Errorf("after expiry: %+v", got)
	}
	// Totals outlive the vessels they came from.
	if s := tb.Stats(now.Add(time.Hour)); s.Messages != 3 || s.PerMinute != 0 {
		t.Errorf("got stats %+v", s)
	}
}

func TestShipTypeNames(t *testing.T) {
	for code, want := range map[uint8]string{
		0: "", 19: "", 30: "Fishing", 36: "Sailing", 37: "Pleasure", 52: "Tug",
		60: "Passenger", 69: "Passenger", 70: "Cargo", 74: "Cargo", 80: "Tanker", 89: "Tanker", 99: "Other",
	} {
		if got := track.ShipTypeName(code); got != want {
			t.Errorf("type %d: got %q, want %q", code, got, want)
		}
	}
}

func TestRangeBearing(t *testing.T) {
	// One minute of latitude is one nautical mile, by definition.
	nm, brg := track.RangeBearing(37, -122, 38, -122)
	if math.Abs(nm-60) > 0.1 || brg != 0 {
		t.Errorf("due north: got %.2f nm at %.1f", nm, brg)
	}
	// San Francisco to Los Angeles is about 300 nm to the south-east.
	nm, brg = track.RangeBearing(37.62, -122.38, 33.94, -118.41)
	if math.Abs(nm-293) > 3 || track.CompassPoint(brg) != "SE" || track.CompassArrow(brg) != "↘" {
		t.Errorf("SFO to LAX: got %.1f nm at %.1f (%s)", nm, brg, track.CompassPoint(brg))
	}
	if _, brg = track.RangeBearing(0, 0, 0, -1); brg != 270 || track.CompassPoint(brg) != "W" {
		t.Errorf("due west: got %.1f", brg)
	}
	if track.CompassPoint(359) != "N" || track.CompassPoint(22.4) != "N" || track.CompassPoint(22.6) != "NE" {
		t.Error("compass points are misaligned")
	}
}

func TestFormatPosition(t *testing.T) {
	if got := track.FormatPosition(33.75787, -118.27426); got != "33.7579°N 118.2743°W" {
		t.Errorf("got %q", got)
	}
	if got := track.FormatPosition(-33.86, 151.2); got != "33.8600°S 151.2000°E" {
		t.Errorf("got %q", got)
	}
}
