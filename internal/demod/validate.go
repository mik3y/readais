package demod

// lengths gives, for each AIS message type, the shortest and longest
// message in bits, from ITU-R M.1371-5. Types 1 to 27 exist; the rest are
// zero.
//
// Most types have one fixed length. Those that carry free text or binary
// data vary, up to the five-slot maximum.
var lengths = [28]struct{ min, max int }{
	1:  {168, 168}, // position report, class A
	2:  {168, 168}, // position report, class A
	3:  {168, 168}, // position report, class A
	4:  {168, 168}, // base station report
	5:  {424, 424}, // static and voyage data
	6:  {88, 1008}, // addressed binary message
	7:  {72, 168},  // binary acknowledgement, one to four of them
	8:  {56, 1008}, // binary broadcast message
	9:  {168, 168}, // search and rescue aircraft position
	10: {72, 72},   // UTC and date inquiry
	11: {168, 168}, // UTC and date response
	12: {72, 1008}, // addressed safety message
	13: {72, 168},  // safety acknowledgement
	14: {40, 1008}, // safety broadcast message
	15: {88, 160},  // interrogation
	16: {96, 144},  // assigned mode command
	17: {80, 816},  // GNSS corrections broadcast
	18: {168, 168}, // position report, class B
	19: {312, 312}, // extended position report, class B
	20: {72, 160},  // data link management
	21: {272, 360}, // aid to navigation report
	22: {168, 168}, // channel management
	23: {160, 160}, // group assignment command
	24: {160, 168}, // static data report, class B
	25: {40, 168},  // single slot binary message
	26: {60, 1064}, // multiple slot binary message
	27: {96, 96},   // long range position report
}

// plausible rejects frames that passed the CRC but cannot be AIS messages.
//
// The CRC is 16 bits, so one random bit pattern in 65,536 passes it, and
// fifteen decoders chewing on noise produce a steady supply of patterns.
// Left alone that would mean a bogus message every few minutes. Checking
// the type and its length removes nearly all of them: a random frame has
// to claim a real type and happen to be exactly as long as that type is.
func plausible(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	// The type is the first six bits.
	msgType := int(data[0] >> 2)
	if msgType < 1 || msgType >= len(lengths) {
		return false
	}
	// Messages are padded to whole bytes for transmission, so a length
	// here can exceed the nominal one by up to seven bits.
	bits := len(data) * 8
	l := lengths[msgType]
	return bits >= l.min && bits <= (l.max+7)/8*8
}
