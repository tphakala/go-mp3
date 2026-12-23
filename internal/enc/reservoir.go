package enc

// resHardCapBytes is the 9-bit main_data_begin field's limit.
const resHardCapBytes = 511

// mainAreaBytes is the frame's main-data area: frameLength minus the 4-byte
// header minus the side info.
func mainAreaBytes(bitrateIndex, srIndex, padding, nch int) int {
	return frameLength(bitrateIndex, srIndex, padding) - 4 - sideInfoBits(nch)/8
}

// resCapBytes is the occupancy cap: min(511, 7*unpadded area). Design
// decision 2: the 7-area term bounds the FIFO depth to a fixed slot count
// at every rate.
func resCapBytes(bitrateIndex, srIndex, nch int) int {
	area := mainAreaBytes(bitrateIndex, srIndex, 0, nch)
	return min(resHardCapBytes, 7*area)
}

// reservoir tracks main-data occupancy in whole bytes (design decision 1:
// occupancy IS the next frame's main_data_begin).
type reservoir struct{ occ int }

// spendBounds returns the frame's legal PHYSICAL spend range in bytes
// (design decision 3): lo = max(0, occ+area-cap), hi = occ+area. The
// Huffman field capacity is deliberately NOT folded into hi; it caps only
// the codings (allocGC.code): at 320kbps/32kHz mono, area 1419 exceeds the
// 1024 bytes two fields can hold, and a field-capped hi would fall below lo
// near full occupancy.
func (r *reservoir) spendBounds(area, capBytes int) (lo, hi int) {
	hi = r.occ + area
	lo = max(0, r.occ+area-capBytes)
	return lo, hi
}

// ResCapBytesPin exposes the occupancy cap to the internal/dec
// occupancy-replay validator (test-only entry, the AppendFramePin
// precedent), keyed by the header-derived kbps and sample rate. Guards both
// map lookups (carry-forward from Task 1's review: an unknown kbps or
// sampleRateHz would otherwise silently fall through to index 0 and compute
// a wrong, possibly negative cap) with a panic instead, since a caller
// passing an illegal combination is a test-harness bug this pin should
// surface immediately rather than let ripple into a confusing replay
// failure. Defense in depth only: real callers derive kbps/sampleRateHz
// from a decoder-validated header, which already rejects illegal bitrate
// and sample-rate indices at sync.
func ResCapBytesPin(kbps, sampleRateHz, nch int) int {
	bitrateIndex, ok := bitrateIndexForKbps[kbps]
	if !ok {
		panic("enc: ResCapBytesPin: unknown bitrate")
	}
	srIndex, ok := srIndexForRate[sampleRateHz]
	if !ok {
		panic("enc: ResCapBytesPin: unknown sample rate")
	}
	return resCapBytes(bitrateIndex, srIndex, nch)
}

// commitFrame records a coded frame: occupancy gains the unspent bytes.
// Callers guarantee lo <= spentBytes <= hi, so 0 <= occ <= cap holds as an
// invariant (asserted in the reservoir tests; commitFrame itself does no
// bounds checking, trusting the spendBounds-clamped inputs).
func (r *reservoir) commitFrame(area, spentBytes int) {
	r.occ += area - spentBytes
}
