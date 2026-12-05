package dec

import (
	"encoding/binary"

	"github.com/tphakala/go-mp3/internal/bits"
)

// fourThirds and twoNinths mirror the two f-suffixed literal fractions in
// l3Pow43's rational approximation (tools/oracle/minimp3.h:738: 4.f/3 and
// 2.f/9). In C, dividing a float literal by a plain int promotes the int
// straight to float (not double, since one operand is already float and
// float outranks int but is itself the target of the usual arithmetic
// conversion, not double), so both are genuine float32 divisions; Go's
// untyped constant arithmetic, rounded once to float32 on assignment,
// reproduces the same correctly-rounded result.
const (
	fourThirds float32 = 4.0 / 3.0
	twoNinths  float32 = 2.0 / 9.0
)

// l3Pow43 mirrors upstream L3_pow_43 (tools/oracle/minimp3.h:721-740): the
// magnitude x^(4/3) for a dequantized Huffman symbol x, read directly from
// pow43Table for x<129 and otherwise approximated by a rational polynomial
// seeded from the same table.
//
// Float discipline: every literal in this function is float32 (the `f`
// suffix on 1.f/4.f/2.f in the C source), and every division pairs a float
// operand with a plain int (x, 3, 9, mult) rather than a double, so C's
// usual arithmetic conversions promote the int operand directly to
// float32. Unlike l3LdexpQ2's expfracTable (bare, unsuffixed double
// literals), there is no double promotion anywhere in this function, so
// every operation below is plain float32 arithmetic in upstream's exact
// order.
func l3Pow43(x int) float32 {
	if x < 129 {
		return pow43Table[16+x]
	}

	mult := 256
	if x < 1024 {
		mult = 16
		x <<= 3
	}

	sign := 2 * x & 64
	frac := float32((x&63)-sign) / float32((x&^63)+sign)
	// float32() on each product feeding a + forces a rounding barrier that
	// blocks arm64 FMA fusion (a bare local assignment does not; the Go
	// compiler fuses across statements). This preserves the pin's exact order
	// (minimp3 L3_pow_43: g_pow43[...]*(1.f + frac*(4.f/3 + frac*(2.f/9)))*mult):
	// frac*twoNinths rounds, then adds fourThirds; frac*inner rounds, then
	// adds 1; the outer g_pow43[...] * outer * mult is a pure multiply chain
	// that does not fuse and needs no wrap.
	inner := fourThirds + float32(frac*twoNinths)
	outer := 1 + float32(frac*inner)
	return pow43Table[16+((x+sign)>>6)] * outer * float32(mult)
}

// hufReader is l3Huffman's local view of the main-data bitstream, the
// counterpart of upstream's bs_cache/bs_sh/bs_next_ptr locals
// (tools/oracle/minimp3.h:765-776). A peek loads the 64 bits at the byte
// holding pos and shifts out what lies before pos. It returns the real bits
// before limit and zeros for any part of the window at or past it, so the last
// code of a frame whose main data is used to its last bit, shorter than the 5
// bits the big-values loops peek, is still looked up from its own bits.
// Upstream peeks there too: its big-values loops have no limit check, and its
// cache holds whatever bytes follow the main data (loaded at minimp3.h:767 and
// :773-776; the scratch they come from is never cleared). Every lookup table
// repeats a short code's leaf for all trailing bits, so those bytes do not
// change the leaf, and reading zeros only differs from upstream on malformed
// input whose codes run past limit, where the port stays deterministic.
// newHufReader cuts buf at limit's last byte and clears the bits past limit in
// its copy of that byte; the last bytes of buf are read through tail, that copy
// padded with zeros, so a load never runs past buf and no returned bit lies at
// or past limit. Overrun is not latched: no production code reads the
// main-data reader's Overrun (decode.go reads the side-info reader's).
type hufReader struct {
	buf     []byte
	tail    [16]byte
	fastEnd int // byte index from which loads come from tail
	pos     int
	limit   int
}

// newHufReader starts a window at bs's position. bs is not advanced: l3Huffman
// puts the final position back with SetPos. bs's limit must lie in
// [0, 8*len(buf)] and its position must not be negative: bits.NewReaderBits
// clamps the limit's top, and the production reader comes from bits.NewReader,
// whose limit is 8*len(buf). The cut and the mask below only act when the limit
// is short of the buffer or not byte aligned, which production never is; they
// keep the zeros-past-limit rule exact for any limit.
func newHufReader(bs *bits.Reader) hufReader {
	buf, pos, limit := bs.State()
	buf = buf[:(limit+7)>>3]
	h := hufReader{buf: buf, pos: pos, limit: limit}
	h.fastEnd = max(len(buf)-8, 0)
	copy(h.tail[:], buf[h.fastEnd:])
	if r := limit & 7; r != 0 {
		h.tail[len(buf)-1-h.fastEnd] &^= 0xFF >> r // keep the r bits before limit
	}
	return h
}

// peek returns the next n bits (n in [0,24]) without advancing, mirroring
// upstream's PEEK_BITS against bs_cache.
func (h *hufReader) peek(n int) uint32 {
	return h.peekAt(0, n)
}

// peekAt peeks n bits starting skip bits ahead of pos. This is for the one
// site (the count1 "quad" codebook's escape lookup) where upstream peeks bits
// it has already peeked but not yet flushed: tools/oracle/minimp3.h:858's
// `bs_cache << 4 >> (32 - (leaf & 3))` reads (leaf&3) bits starting 4 bits
// into the still-unflushed cache, i.e. peekAt(4, leaf&3).
func (h *hufReader) peekAt(skip, n int) uint32 {
	p := h.pos + skip
	if p >= h.limit {
		return 0
	}
	i := p >> 3
	var w uint64
	if i < h.fastEnd {
		w = binary.BigEndian.Uint64(h.buf[i:])
	} else {
		w = binary.BigEndian.Uint64(h.tail[i-h.fastEnd:])
	}
	return uint32(w << uint(p&7) >> uint(64-n))
}

// flush advances by n bits, mirroring upstream's FLUSH_BITS
// (tools/oracle/minimp3.h:766). Upstream's CHECK_BITS refill has no
// counterpart: every peek loads its own window.
func (h *hufReader) flush(n int) { h.pos += n }

// l3Huffman mirrors upstream L3_huffman (tools/oracle/minimp3.h:742-877):
// decodes gr's Huffman-coded spectral coefficients into dst (576 entries,
// dequantized against scf and gr's global gain via scf's already-applied
// scaling), reading bits through a local hufReader window that starts at bs's
// current position (the reads do not advance bs), and finally sets bs's
// position to layer3gr, mirroring upstream's unconditional
// `bs->pos = layer3gr_limit` at the very end regardless of how far the
// actual decode reached.
//
// dst is not zeroed by this function: upstream relies on the caller
// memset-ing mp3dec_scratch_t.grbuf before every granule
// (tools/oracle/minimp3.h:1772), so any dst entries beyond what this
// function actually writes are left however the caller initialized them,
// exactly mirroring upstream.
//
//nolint:gocognit,gocyclo // faithful port of minimp3 L3_huffman; structure mirrors the pin for auditability and bit-exactness
func l3Huffman(dst []float32, bs *bits.Reader, gr *grInfo, scf []float32, layer3gr int) {
	h := newHufReader(bs)
	dstIdx, sfbIdx, scfIdx := 0, 0, 0
	one := float32(0)
	ireg := 0
	bigValCnt := int(gr.bigValues)
	sfb := gr.sfbTab

	for bigValCnt > 0 {
		tabNum := int(gr.tableSelect[ireg])
		sfbCnt := int(gr.regionCount[ireg])
		ireg++
		codebook := huffTabs[huffTabIndex[tabNum]:]
		linbits := int(linbitsTable[tabNum])

		if linbits != 0 {
			for {
				np := int(sfb[sfbIdx]) / 2
				sfbIdx++
				pairsToDecode := min(bigValCnt, np)
				one = scf[scfIdx]
				scfIdx++

				for {
					// Codeword lookup, identical in upstream's linbits and
					// no-linbits branches (tools/oracle/minimp3.h:791-801 and
					// :828-838): peek 5 bits, follow negative ("escape") entries
					// by widening the peek per the entry's low 3 bits and
					// re-indexing with its remaining bits, then flush the leaf's
					// code length. Inlined at both sites so h stays in registers.
					leaf := int(codebook[h.peek(5)])
					if leaf < 0 {
						w := 5
						for leaf < 0 {
							h.flush(w)
							w = leaf & 7
							// codebook[PEEK_BITS(w) - (leaf>>3)]: leaf>>3 is a
							// signed shift of a negative int and PEEK_BITS(w) is
							// uint32_t, so C converts the int to uint32_t before
							// subtracting; the wraparound adds the magnitude of
							// leaf>>3, which uint32(leaf>>3) reproduces.
							leaf = int(codebook[h.peek(w)-uint32(leaf>>3)])
						}
					}
					h.flush(leaf >> 8)

					for range 2 {
						lsb := leaf & 0x0F
						if lsb == 15 {
							lsb += int(h.peek(linbits))
							h.flush(linbits)
							sign := float32(1)
							if h.peek(1) != 0 {
								sign = -1
							}
							dst[dstIdx] = one * l3Pow43(lsb) * sign
						} else {
							sign := 0
							if h.peek(1) != 0 {
								sign = 1
							}
							dst[dstIdx] = pow43Table[16+lsb-16*sign] * one
						}
						h.flush(b2i(lsb != 0)) // FLUSH_BITS(lsb != 0), branch-free
						dstIdx++
						leaf >>= 4
					}

					pairsToDecode--
					if pairsToDecode == 0 {
						break
					}
				}

				bigValCnt -= np
				sfbCnt--
				if bigValCnt <= 0 || sfbCnt < 0 {
					break
				}
			}
		} else {
			for {
				np := int(sfb[sfbIdx]) / 2
				sfbIdx++
				pairsToDecode := min(bigValCnt, np)
				one = scf[scfIdx]
				scfIdx++

				for {
					// Codeword lookup, as in the linbits branch above.
					leaf := int(codebook[h.peek(5)])
					if leaf < 0 {
						w := 5
						for leaf < 0 {
							h.flush(w)
							w = leaf & 7
							leaf = int(codebook[h.peek(w)-uint32(leaf>>3)])
						}
					}
					h.flush(leaf >> 8)

					for range 2 {
						lsb := leaf & 0x0F
						sign := 0
						if h.peek(1) != 0 {
							sign = 1
						}
						dst[dstIdx] = pow43Table[16+lsb-16*sign] * one
						h.flush(b2i(lsb != 0)) // FLUSH_BITS(lsb != 0), branch-free
						dstIdx++
						leaf >>= 4
					}

					pairsToDecode--
					if pairsToDecode == 0 {
						break
					}
				}

				bigValCnt -= np
				sfbCnt--
				if bigValCnt <= 0 || sfbCnt < 0 {
					break
				}
			}
		}
	}

	np := 1 - bigValCnt
	for {
		codebookCount1 := tab32Table[:]
		if gr.count1Table != 0 {
			codebookCount1 = tab33Table[:]
		}
		leaf := int(codebookCount1[h.peek(4)])
		if leaf&8 == 0 {
			leaf = int(codebookCount1[(leaf>>3)+int(h.peekAt(4, leaf&3))])
		}
		h.flush(leaf & 7)
		if h.pos > layer3gr {
			break
		}

		np--
		if np == 0 {
			np = int(sfb[sfbIdx]) / 2
			sfbIdx++
			if np == 0 {
				break
			}
			one = scf[scfIdx]
			scfIdx++
		}
		if leaf&128 != 0 {
			v := one
			if h.peek(1) != 0 {
				v = -one
			}
			dst[dstIdx+0] = v
			h.flush(1)
		}
		if leaf&64 != 0 {
			v := one
			if h.peek(1) != 0 {
				v = -one
			}
			dst[dstIdx+1] = v
			h.flush(1)
		}

		np--
		if np == 0 {
			np = int(sfb[sfbIdx]) / 2
			sfbIdx++
			if np == 0 {
				break
			}
			one = scf[scfIdx]
			scfIdx++
		}
		if leaf&32 != 0 {
			v := one
			if h.peek(1) != 0 {
				v = -one
			}
			dst[dstIdx+2] = v
			h.flush(1)
		}
		if leaf&16 != 0 {
			v := one
			if h.peek(1) != 0 {
				v = -one
			}
			dst[dstIdx+3] = v
			h.flush(1)
		}

		dstIdx += 4
	}

	bs.SetPos(layer3gr)
}

// b2i is 1 for true and 0 for false; the compiler lowers it to a
// conditional set, so a data-dependent flush costs no branch.
func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
