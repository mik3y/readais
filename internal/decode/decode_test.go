package decode_test

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	ais "github.com/BertoldVdb/go-ais"

	"github.com/mik3y/readais/internal/aistest"
	"github.com/mik3y/readais/internal/decode"
)

// The worked examples from the gpsd AIVDM documentation.
var (
	position = aistest.Dearmor("177KQJ5000G?tO`K>RA1wUbN0TKH", 0)
	static   = aistest.Dearmor("55P5TL01VIaAL@7WKO@mBplU@<PDhh000000001S;AJ::4A80?4i@E531@0000000000000", 2)
)

func TestHeader(t *testing.T) {
	for _, tc := range []struct {
		data    []byte
		msgType int
		mmsi    uint32
	}{
		{position, 1, 477553000},
		{static, 5, 369190000},
		{nil, 0, 0},
	} {
		msgType, mmsi := decode.Header(tc.data)
		if msgType != tc.msgType || mmsi != tc.mmsi {
			t.Errorf("got type %d from %d, want type %d from %d", msgType, mmsi, tc.msgType, tc.mmsi)
		}
	}
}

func TestDecodePosition(t *testing.T) {
	got, ok := decode.NewDecoder().Decode(position).(ais.PositionReport)
	if !ok {
		t.Fatal("not decoded as a position report")
	}
	if got.UserID != 477553000 || got.NavigationalStatus != 5 {
		t.Errorf("got MMSI %d, status %d", got.UserID, got.NavigationalStatus)
	}
	// Moored in Seattle.
	if math.Abs(float64(got.Latitude)-47.5828) > 1e-4 || math.Abs(float64(got.Longitude)+122.3458) > 1e-4 {
		t.Errorf("got position %v, %v", got.Latitude, got.Longitude)
	}
}

func TestDecodeStatic(t *testing.T) {
	got, ok := decode.NewDecoder().Decode(static).(ais.ShipStaticData)
	if !ok {
		t.Fatal("not decoded as ship static data")
	}
	if got.Name != "MT.MITCHELL" || got.CallSign != "WDA9674" || got.Destination != "SEATTLE" {
		t.Errorf("got name %q, call sign %q, destination %q", got.Name, got.CallSign, got.Destination)
	}
}

func TestDecodeGarbage(t *testing.T) {
	d := decode.NewDecoder()
	// A position report cut short: valid type, too few bits.
	if got := d.Decode(position[:10]); got != nil {
		t.Errorf("decoded a truncated message as %T", got)
	}
	if got := d.Decode(nil); got != nil {
		t.Errorf("decoded nothing as %T", got)
	}
}

func TestJSON(t *testing.T) {
	rec := decode.Record{
		Time:    time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		Channel: "B",
		NMEA:    []string{"!AIVDM,1,1,,B,177KQJ5000G?tO`K>RA1wUbN0TKH,0*5F"},
		Message: decode.NewDecoder().Decode(position),
	}
	rec.Type, rec.MMSI = decode.Header(position)
	line := string(decode.JSON(rec))

	if strings.Contains(line, "\n") {
		t.Error("output spans more than one line")
	}
	// The payload must survive as written, not as > escapes.
	if !strings.Contains(line, rec.NMEA[0]) {
		t.Errorf("sentence not found verbatim in %s", line)
	}
	var back struct {
		Time    time.Time
		Channel string
		Type    int
		MMSI    uint32
		Message struct{ Latitude float64 }
	}
	if err := json.Unmarshal([]byte(line), &back); err != nil {
		t.Fatal(err)
	}
	if !back.Time.Equal(rec.Time) || back.Channel != "B" || back.Type != 1 || back.MMSI != 477553000 {
		t.Errorf("envelope came back as %+v", back)
	}
	if math.Abs(back.Message.Latitude-47.5828) > 1e-4 {
		t.Errorf("latitude came back as %v", back.Message.Latitude)
	}

	// An undecodable message keeps its envelope and drops the fields.
	rec.Message = nil
	if line := string(decode.JSON(rec)); strings.Contains(line, `"message"`) {
		t.Errorf("empty message was written: %s", line)
	}
}
