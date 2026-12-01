// Package track keeps a picture of the stations currently being heard,
// built up from the AIS messages they send.
//
// No single message says everything about a vessel. Position reports
// (types 1-3, 18) arrive every few seconds and carry where it is and how
// it is moving; static reports (types 5, 24) arrive every six minutes and
// carry its name, type and destination. A Table merges them by MMSI.
package track

import (
	"sync"
	"time"

	ais "github.com/BertoldVdb/go-ais"

	"github.com/mik3y/readais/internal/decode"
)

// Kind is the sort of station behind an MMSI.
type Kind int

const (
	Unknown     Kind = iota
	ClassA           // ships required to carry AIS
	ClassB           // smaller craft carrying it voluntarily
	BaseStation      // shore stations
	NavAid           // buoys, lights and other aids to navigation
	Aircraft         // search and rescue aircraft
)

// Vessel is what is known about one station. Fields that have not been
// received yet are zero, and the Has fields tell a real zero from a missing
// value.
type Vessel struct {
	MMSI uint32
	Kind Kind

	Name        string
	CallSign    string
	Destination string
	IMO         uint32
	// ShipType is the two-digit ship and cargo type; NavAidType is the
	// equivalent for aids to navigation. Zero means not known.
	ShipType   uint8
	NavAidType uint8
	// Length and Beam are in metres, Draught in metres.
	Length, Beam int
	Draught      float64
	// ETA is the crew-entered arrival time. The year is not transmitted.
	ETA    ais.FieldETA
	HasETA bool

	Lat, Lon    float64
	HasPosition bool
	PositionAt  time.Time

	NavStatus    uint8
	HasNavStatus bool
	SOG          float64 // speed over ground, knots
	HasSOG       bool
	COG          float64 // course over ground, degrees true
	HasCOG       bool
	Heading      int // degrees true
	HasHeading   bool

	// Signal is the signal quality of the latest message, or nil if it
	// is not known.
	Signal *decode.Signal

	FirstSeen time.Time
	LastSeen  time.Time
	Messages  int
	LastType  int  // AIS message type of the latest message
	Channel   byte // channel of the latest message, 'A' or 'B'
}

// Stats summarises everything received, including from stations that have
// since been dropped.
type Stats struct {
	Messages  int
	ChannelA  int
	ChannelB  int
	PerMinute int // messages in the last 60 seconds
}

// Table is the set of stations heard recently. It is safe for concurrent
// use.
type Table struct {
	mu      sync.Mutex
	vessels map[uint32]*Vessel
	stats   Stats

	// Messages per second for the last minute, as a ring indexed by Unix
	// time modulo its length.
	rate     [60]int
	rateTime [60]int64
}

// NewTable returns an empty table.
func NewTable() *Table {
	return &Table{vessels: map[uint32]*Vessel{}}
}

// Update records one message. packet is the decoded message, or nil if it
// could not be decoded; the station still counts as heard.
// signal describes its radio signal, and may be nil.
func (t *Table) Update(now time.Time, channel byte, msgType int, mmsi uint32, packet ais.Packet, signal *decode.Signal) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.stats.Messages++
	if channel == 'B' {
		t.stats.ChannelB++
	} else {
		t.stats.ChannelA++
	}
	sec := now.Unix()
	slot := int(sec % int64(len(t.rate)))
	if t.rateTime[slot] < sec {
		t.rateTime[slot], t.rate[slot] = sec, 0
	}
	if t.rateTime[slot] == sec {
		t.rate[slot]++
	}

	v := t.vessels[mmsi]
	if v == nil {
		v = &Vessel{MMSI: mmsi, FirstSeen: now, Kind: kindFromMMSI(mmsi)}
		t.vessels[mmsi] = v
	}
	v.LastSeen = now
	v.Messages++
	v.LastType = msgType
	v.Channel = channel
	v.Signal = signal
	v.apply(now, packet)
}

// apply merges the contents of one message into v.
func (v *Vessel) apply(now time.Time, packet ais.Packet) {
	switch m := packet.(type) {
	case ais.PositionReport: // types 1, 2, 3
		v.Kind = ClassA
		v.setPosition(now, float64(m.Latitude), float64(m.Longitude))
		v.setMotion(float64(m.Sog), float64(m.Cog), int(m.TrueHeading))
		v.NavStatus, v.HasNavStatus = m.NavigationalStatus, m.NavigationalStatus != 15

	case ais.BaseStationReport: // types 4, 11
		// Type 11 is the same report sent by a ship in reply to a query.
		if m.MessageID == 4 {
			v.Kind = BaseStation
		}
		v.setPosition(now, float64(m.Latitude), float64(m.Longitude))

	case ais.ShipStaticData: // type 5
		v.Kind = ClassA
		v.Name, v.CallSign, v.Destination = m.Name, m.CallSign, m.Destination
		v.IMO = m.ImoNumber
		v.ShipType = m.Type
		v.setDimension(m.Dimension)
		v.Draught = float64(m.MaximumStaticDraught)
		v.ETA, v.HasETA = m.Eta, m.Eta.Month >= 1 && m.Eta.Month <= 12 && m.Eta.Day >= 1 && m.Eta.Day <= 31

	case ais.StandardSearchAndRescueAircraftReport: // type 9
		v.Kind = Aircraft
		v.setPosition(now, float64(m.Latitude), float64(m.Longitude))
		// Aircraft speed is in whole knots, with 1023 for not available.
		if m.Sog < 1023 {
			v.SOG, v.HasSOG = float64(m.Sog), true
		}
		if c := float64(m.Cog); c < 360 {
			v.COG, v.HasCOG = c, true
		}

	case ais.StandardClassBPositionReport: // type 18
		v.Kind = ClassB
		v.setPosition(now, float64(m.Latitude), float64(m.Longitude))
		v.setMotion(float64(m.Sog), float64(m.Cog), int(m.TrueHeading))

	case ais.ExtendedClassBPositionReport: // type 19
		v.Kind = ClassB
		v.setPosition(now, float64(m.Latitude), float64(m.Longitude))
		v.setMotion(float64(m.Sog), float64(m.Cog), int(m.TrueHeading))
		v.Name, v.ShipType = m.Name, m.Type
		v.setDimension(m.Dimension)

	case ais.AidsToNavigationReport: // type 21
		v.Kind = NavAid
		v.Name = m.Name + m.NameExtension
		v.NavAidType = m.Type
		v.setPosition(now, float64(m.Latitude), float64(m.Longitude))
		v.setDimension(m.Dimension)

	case ais.StaticDataReport: // type 24, sent in two parts
		// Mostly class B, though class A may send it too; do not demote.
		if v.Kind == Unknown {
			v.Kind = ClassB
		}
		if !m.PartNumber {
			v.Name = m.ReportA.Name
		} else {
			v.CallSign = m.ReportB.CallSign
			v.ShipType = m.ReportB.ShipType
			v.setDimension(m.ReportB.Dimension)
		}

	case ais.LongRangeAisBroadcastMessage: // type 27
		v.setPosition(now, float64(m.Latitude), float64(m.Longitude))
		v.NavStatus, v.HasNavStatus = m.NavigationalStatus, m.NavigationalStatus != 15
		if m.Sog < 63 {
			v.SOG, v.HasSOG = float64(m.Sog), true
		}
		if m.Cog < 360 {
			v.COG, v.HasCOG = float64(m.Cog), true
		}
	}
}

// setPosition stores a position unless it is one of the "not available"
// values (latitude 91, longitude 181) or otherwise off the globe.
func (v *Vessel) setPosition(now time.Time, lat, lon float64) {
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return
	}
	v.Lat, v.Lon, v.HasPosition, v.PositionAt = lat, lon, true, now
}

// setMotion stores speed, course and heading, each of which has its own
// "not available" value: 102.3 knots, 360 degrees and 511 degrees.
func (v *Vessel) setMotion(sog, cog float64, heading int) {
	if v.HasSOG = sog < 102.3; v.HasSOG {
		v.SOG = sog
	}
	if v.HasCOG = cog < 360; v.HasCOG {
		v.COG = cog
	}
	if v.HasHeading = heading < 360; v.HasHeading {
		v.Heading = heading
	}
}

// setDimension converts the four distances from the GPS antenna to the
// bow, stern, port and starboard sides into a length and beam.
func (v *Vessel) setDimension(d ais.FieldDimension) {
	if length, beam := int(d.A)+int(d.B), int(d.C)+int(d.D); length > 0 || beam > 0 {
		v.Length, v.Beam = length, beam
	}
}

// kindFromMMSI makes a first guess from the shape of the number, for
// stations that have not yet sent anything more telling. MMSIs have nine
// digits, and the leading ones are reserved for certain kinds of station.
func kindFromMMSI(mmsi uint32) Kind {
	switch {
	case mmsi/10_000_000 == 0: // 00MIDXXXX
		return BaseStation
	case mmsi/1_000_000 == 111: // 111MIDXXX
		return Aircraft
	case mmsi/10_000_000 == 99: // 99MIDXXXX
		return NavAid
	}
	return Unknown
}

// Expire forgets stations not heard from for longer than maxAge.
func (t *Table) Expire(now time.Time, maxAge time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for mmsi, v := range t.vessels {
		if now.Sub(v.LastSeen) > maxAge {
			delete(t.vessels, mmsi)
		}
	}
}

// Snapshot returns a copy of every station, in no particular order.
func (t *Table) Snapshot() []Vessel {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Vessel, 0, len(t.vessels))
	for _, v := range t.vessels {
		out = append(out, *v)
	}
	return out
}

// Stats returns the running totals as of now.
func (t *Table) Stats(now time.Time) Stats {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.stats
	sec := now.Unix()
	for i, at := range t.rateTime {
		if sec-at < int64(len(t.rate)) && at <= sec {
			s.PerMinute += t.rate[i]
		}
	}
	return s
}
