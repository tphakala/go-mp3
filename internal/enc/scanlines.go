package enc

import mbits "math/bits"

// lineScan is what the bit counting needs to know about a quantized granule
// besides the pairs' magnitudes. The kernels write last at offset 0, big at 4 and
// nz at 8.
type lineScan struct {
	last int32      // pairs up to and including the last nonzero one
	big  int32      // lines up to and including the last one above 1
	nz   [18]uint32 // bit i%32 of word i/32 is set when line i is nonzero
}

// scanLinesGo fills s from ix and idx[p] with min(x,15)<<4 | min(y,15) for the
// magnitudes (x, y) of pair p. It is the reference for the kernels and the code
// the other builds run. No magnitude may exceed maxQuant: the kernels narrow the
// lines to 16 bits.
func scanLinesGo(ix *[576]int32, idx *[288]uint16, s *lineScan) {
	*s = lineScan{}
	for p := range idx {
		a, b := abs32(ix[2*p]), abs32(ix[2*p+1])
		idx[p] = uint16(min(a, 15)<<4 | min(b, 15))
		if a|b != 0 {
			s.last = int32(p + 1)
		}
		if b > 1 {
			s.big = int32(2*p + 2)
		} else if a > 1 {
			s.big = int32(2*p + 1)
		}
		var z uint32
		if a != 0 {
			z = 1
		}
		if b != 0 {
			z |= 2
		}
		s.nz[p>>4] |= z << (2 * (p & 15))
	}
}

// partition is partitionSpectrum from a scan: the zero region ends at the last
// nonzero pair, and the count1 quads reach down from there to the last line
// above 1.
func (s *lineScan) partition() spectrumPartition {
	end := 2 * int(s.last)
	count1 := (end - int(s.big)) / 4
	return spectrumPartition{bigValues: end/2 - 2*count1, count1: count1}
}

// count1Bits returns the bits of part's count1 quads under the cheaper of table
// A and table B, and which table that is (0 = A, 1 = B). Every line there is -1,
// 0 or 1, so the presence bits are the magnitudes.
func (s *lineScan) count1Bits(part spectrumPartition) (bitsCost int, table uint8) {
	costA, signs := 0, 0
	i := 2 * part.bigValues
	for n := part.count1; n > 0; {
		w := uint64(s.nz[i>>5])
		if i>>5 < 17 {
			w |= uint64(s.nz[i>>5+1]) << 32
		}
		w >>= i & 31
		m := min(n, 8)
		v := uint32(w) & uint32(uint64(1)<<(4*m)-1)
		signs += mbits.OnesCount32(v)
		for range m {
			costA += int(count1ALenRev[v&15])
			v >>= 4
		}
		i += 32
		n -= m
	}
	costA += signs
	costB := 4*part.count1 + signs
	if costA <= costB {
		return costA, 0
	}
	return costB, 1
}

// count1ALenRev is count1A's codeword lengths by presence pattern as nz holds it,
// the first line of the quad in the lowest bit (quadIndex has it in the highest).
var count1ALenRev = func() (a [16]uint8) {
	for i := range a {
		a[i] = count1A[mbits.Reverse8(uint8(i))>>4].len
	}
	return a
}()
