package track

import (
	"fmt"
	"math"
)

// TypeName describes what sort of station v is, as specifically as the
// messages received so far allow. It returns "" when nothing is known.
func (v *Vessel) TypeName() string {
	switch v.Kind {
	case BaseStation:
		return "Base station"
	case NavAid:
		return "Nav aid"
	case Aircraft:
		return "SAR aircraft"
	}
	if name := ShipTypeName(v.ShipType); name != "" {
		return name
	}
	switch v.Kind {
	case ClassA:
		return "Ship"
	case ClassB:
		return "Class B"
	}
	return ""
}

// ShipTypeName names a ship and cargo type code. The first digit gives the
// category; for categories 6 to 9 the second digit only describes how
// hazardous the cargo is, and is ignored here.
func ShipTypeName(code uint8) string {
	switch code {
	case 30:
		return "Fishing"
	case 31, 32:
		return "Towing"
	case 33:
		return "Dredger"
	case 34:
		return "Diving"
	case 35:
		return "Military"
	case 36:
		return "Sailing"
	case 37:
		return "Pleasure"
	case 50:
		return "Pilot"
	case 51:
		return "Search & rescue"
	case 52:
		return "Tug"
	case 53:
		return "Port tender"
	case 54:
		return "Anti-pollution"
	case 55:
		return "Law enforcement"
	case 58:
		return "Medical"
	}
	switch code / 10 {
	case 2:
		return "Wing in ground"
	case 4:
		return "High-speed"
	case 5:
		return "Special craft"
	case 6:
		return "Passenger"
	case 7:
		return "Cargo"
	case 8:
		return "Tanker"
	case 9:
		return "Other"
	}
	return ""
}

var navStatusNames = [16]string{
	0:  "Under way",
	1:  "At anchor",
	2:  "Not under command",
	3:  "Restricted",
	4:  "Constrained",
	5:  "Moored",
	6:  "Aground",
	7:  "Fishing",
	8:  "Sailing",
	14: "AIS-SART",
}

// StatusName names v's navigational status, or returns "" if it has none.
func (v *Vessel) StatusName() string {
	if !v.HasNavStatus || int(v.NavStatus) >= len(navStatusNames) {
		return ""
	}
	return navStatusNames[v.NavStatus]
}

// FormatPosition writes a position the way a chart would, for example
// "33.7579°N 118.2743°W". Four decimal places is about ten metres.
func FormatPosition(lat, lon float64) string {
	ns, ew := 'N', 'E'
	if lat < 0 {
		ns, lat = 'S', -lat
	}
	if lon < 0 {
		ew, lon = 'W', -lon
	}
	return fmt.Sprintf("%.4f°%c %.4f°%c", lat, ns, lon, ew)
}

const earthRadiusNM = 3440.065 // mean radius in nautical miles

// RangeBearing returns the great-circle distance in nautical miles and the
// initial bearing in degrees true from the first point to the second.
func RangeBearing(lat1, lon1, lat2, lon2 float64) (nm, bearing float64) {
	const rad = math.Pi / 180
	p1, p2 := lat1*rad, lat2*rad
	dp, dl := (lat2-lat1)*rad, (lon2-lon1)*rad

	// Haversine formula.
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	nm = 2 * earthRadiusNM * math.Asin(math.Min(1, math.Sqrt(a)))

	y := math.Sin(dl) * math.Cos(p2)
	x := math.Cos(p1)*math.Sin(p2) - math.Sin(p1)*math.Cos(p2)*math.Cos(dl)
	bearing = math.Mod(math.Atan2(y, x)/rad+360, 360)
	return nm, bearing
}

var compassPoints = [8]string{"N", "NE", "E", "SE", "S", "SW", "W", "NW"}
var compassArrows = [8]string{"↑", "↗", "→", "↘", "↓", "↙", "←", "↖"}

func octant(degrees float64) int {
	return int(math.Mod(degrees+22.5+360, 360) / 45)
}

// CompassPoint returns the nearest of the eight compass points.
func CompassPoint(degrees float64) string { return compassPoints[octant(degrees)] }

// CompassArrow returns an arrow pointing the given way, with north up.
func CompassArrow(degrees float64) string { return compassArrows[octant(degrees)] }
