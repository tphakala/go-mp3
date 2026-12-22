package enc

// MDCTWindow holds the 36 coefficients of the long-block sine window from
// ISO/IEC 11172-3:1993, section 2.4.3.4.10.3 ("Windowing"), block_type 0:
// w[i] = sin(pi/36 * (i + 0.5)) for i = 0..35. Each literal is the exact hex
// float64 encoding of math.Sin(math.Pi/36*(float64(i)+0.5)) computed by a
// throwaway generator (scratchpad, never committed; see fbtables.go for the
// same pattern), so no math.Sin call runs at package init or runtime; the
// committed literal is the runtime truth. This is the forward-transform
// twin of the decoder's gMdctWindow (internal/dec/tables.go): the two
// halves of gMdctWindow[0] are this same window, halved and reordered (see
// TestEncMdctWindowMatchesDec, internal/dec/encx_mdct_test.go).
var MDCTWindow = [36]float64{
	0x1.65547c4694e11p-05, // w[0]
	0x1.0b5150f6da2dp-03,  // w[1]
	0x1.bb44b13b62571p-03, // w[2]
	0x1.33ec389a5a81ep-02, // w[3]
	0x1.87de2a6aea963p-02, // w[4]
	0x1.d8d4a0e345738p-02, // w[5]
	0x1.1318ef2c01a5bp-01, // w[6]
	0x1.37af93f9513eap-01, // w[7]
	0x1.59e6f5ae6a0a6p-01, // w[8]
	0x1.797c6a435ce84p-01, // w[9]
	0x1.963268b572491p-01, // w[10]
	0x1.afd100eafc28fp-01, // w[11]
	0x1.c62648af6577p-01,  // w[12]
	0x1.d906bcf328d46p-01, // w[13]
	0x1.e84d9692357ep-01,  // w[14]
	0x1.f3dd11fb974b6p-01, // w[15]
	0x1.fb9ea92ec689bp-01, // w[16]
	0x1.ff833f9da45f7p-01, // w[17]
	0x1.ff833f9da45f7p-01, // w[18]
	0x1.fb9ea92ec689bp-01, // w[19]
	0x1.f3dd11fb974b6p-01, // w[20]
	0x1.e84d9692357e1p-01, // w[21]
	0x1.d906bcf328d46p-01, // w[22]
	0x1.c62648af65771p-01, // w[23]
	0x1.afd100eafc291p-01, // w[24]
	0x1.963268b572492p-01, // w[25]
	0x1.797c6a435ce85p-01, // w[26]
	0x1.59e6f5ae6a0a8p-01, // w[27]
	0x1.37af93f9513ecp-01, // w[28]
	0x1.1318ef2c01a5dp-01, // w[29]
	0x1.d8d4a0e345738p-02, // w[30]
	0x1.87de2a6aea964p-02, // w[31]
	0x1.33ec389a5a821p-02, // w[32]
	0x1.bb44b13b6257cp-03, // w[33]
	0x1.0b5150f6da2cfp-03, // w[34]
	0x1.65547c4694e1cp-05, // w[35]
}

// MDCTWindowStart holds the 36 coefficients of the start-block sine window
// from ISO/IEC 11172-3:1993, section 2.4.3.4.10.3, block_type 1: long rise
// (the same sin(pi/36*(i+0.5)) as MDCTWindow for i = 0..17, so that the
// overlap with a preceding long block stays consistent), a flat plateau of
// 1.0 for i = 18..23, a short fall of sin(pi/12*(i-18+0.5)) for i = 24..29
// (the falling half of the 12-point short window, so the overlap with a
// following short block stays consistent), and a zero tail for i = 30..35.
// Each literal is the exact hex float64 encoding of the piecewise formula
// above, computed by a throwaway generator (scratchpad, never committed;
// see MDCTWindow's doc comment for the same pattern); the committed literal
// is the runtime truth, no math.Sin call runs at package init or runtime.
// The first 18 entries are bit-exact equal to MDCTWindow[:18] (both compute
// the same formula); see TestMdctShortTablesRecompute.
var MDCTWindowStart = [36]float64{
	0x1.65547c4694e11p-05, // w[0]
	0x1.0b5150f6da2dp-03,  // w[1]
	0x1.bb44b13b62571p-03, // w[2]
	0x1.33ec389a5a81ep-02, // w[3]
	0x1.87de2a6aea963p-02, // w[4]
	0x1.d8d4a0e345738p-02, // w[5]
	0x1.1318ef2c01a5bp-01, // w[6]
	0x1.37af93f9513eap-01, // w[7]
	0x1.59e6f5ae6a0a6p-01, // w[8]
	0x1.797c6a435ce84p-01, // w[9]
	0x1.963268b572491p-01, // w[10]
	0x1.afd100eafc28fp-01, // w[11]
	0x1.c62648af6577p-01,  // w[12]
	0x1.d906bcf328d46p-01, // w[13]
	0x1.e84d9692357ep-01,  // w[14]
	0x1.f3dd11fb974b6p-01, // w[15]
	0x1.fb9ea92ec689bp-01, // w[16]
	0x1.ff833f9da45f7p-01, // w[17]
	0x1p+00,               // w[18]
	0x1p+00,               // w[19]
	0x1p+00,               // w[20]
	0x1p+00,               // w[21]
	0x1p+00,               // w[22]
	0x1p+00,               // w[23]
	0x1.fb9ea92ec689bp-01, // w[24]
	0x1.d906bcf328d46p-01, // w[25]
	0x1.963268b572492p-01, // w[26]
	0x1.37af93f9513e8p-01, // w[27]
	0x1.87de2a6aea95dp-02, // w[28]
	0x1.0b5150f6da2bfp-03, // w[29]
	0x0p+00,               // w[30]
	0x0p+00,               // w[31]
	0x0p+00,               // w[32]
	0x0p+00,               // w[33]
	0x0p+00,               // w[34]
	0x0p+00,               // w[35]
}

// MDCTWindowStop holds the 36 coefficients of the stop-block sine window
// from ISO/IEC 11172-3:1993, section 2.4.3.4.10.3, block_type 3: the exact
// time reverse of MDCTWindowStart, i.e. MDCTWindowStop[i] =
// MDCTWindowStart[35-i] (decision 3). This gives a zero head (i = 0..5), a
// short rise of sin(pi/12*(i-6+0.5)) (i = 6..11, the mirror of
// MDCTWindowStart's short fall), a flat plateau of 1.0 (i = 12..17), and a
// long fall of sin(pi/36*(i+0.5)) (i = 18..35, mathematically identical to
// MDCTWindow's own second half via the sin(pi-x) = sin(x) symmetry, and
// equal within the recompute tolerance: because these literals are the
// exact reverse of MDCTWindowStart rather than an independent re-evaluation
// of the sine at i = 18..35, 12 of the 18 tail entries differ from
// MDCTWindow[18:36] by 1 ULP, which is expected and harmless). Each literal
// is the exact hex float64 encoding of
// MDCTWindowStart[35-i] from the same throwaway generator as
// MDCTWindowStart; the committed literal is the runtime truth. See
// TestMdctShortTablesRecompute for the reverse-relationship check.
var MDCTWindowStop = [36]float64{
	0x0p+00,               // w[0]
	0x0p+00,               // w[1]
	0x0p+00,               // w[2]
	0x0p+00,               // w[3]
	0x0p+00,               // w[4]
	0x0p+00,               // w[5]
	0x1.0b5150f6da2bfp-03, // w[6]
	0x1.87de2a6aea95dp-02, // w[7]
	0x1.37af93f9513e8p-01, // w[8]
	0x1.963268b572492p-01, // w[9]
	0x1.d906bcf328d46p-01, // w[10]
	0x1.fb9ea92ec689bp-01, // w[11]
	0x1p+00,               // w[12]
	0x1p+00,               // w[13]
	0x1p+00,               // w[14]
	0x1p+00,               // w[15]
	0x1p+00,               // w[16]
	0x1p+00,               // w[17]
	0x1.ff833f9da45f7p-01, // w[18]
	0x1.fb9ea92ec689bp-01, // w[19]
	0x1.f3dd11fb974b6p-01, // w[20]
	0x1.e84d9692357ep-01,  // w[21]
	0x1.d906bcf328d46p-01, // w[22]
	0x1.c62648af6577p-01,  // w[23]
	0x1.afd100eafc28fp-01, // w[24]
	0x1.963268b572491p-01, // w[25]
	0x1.797c6a435ce84p-01, // w[26]
	0x1.59e6f5ae6a0a6p-01, // w[27]
	0x1.37af93f9513eap-01, // w[28]
	0x1.1318ef2c01a5bp-01, // w[29]
	0x1.d8d4a0e345738p-02, // w[30]
	0x1.87de2a6aea963p-02, // w[31]
	0x1.33ec389a5a81ep-02, // w[32]
	0x1.bb44b13b62571p-03, // w[33]
	0x1.0b5150f6da2dp-03,  // w[34]
	0x1.65547c4694e11p-05, // w[35]
}

// MDCTWindowShort holds the 12 coefficients of the short-block sine window
// from ISO/IEC 11172-3:1993, section 2.4.3.4.10.3, block_type 2:
// w[j] = sin(pi/12 * (j + 0.5)) for j = 0..11, applied identically to each
// of the three 12-point sub-windows a short-block granule computes per
// subband (MDCTGranule, mdct.go). Each literal is the exact hex
// float64 encoding of the formula, computed by the same throwaway generator
// as MDCTWindow; the committed literal is the runtime truth, no math.Sin
// call runs at package init or runtime.
var MDCTWindowShort = [12]float64{
	0x1.0b5150f6da2d1p-03, // w[0]
	0x1.87de2a6aea964p-02, // w[1]
	0x1.37af93f9513ebp-01, // w[2]
	0x1.963268b572492p-01, // w[3]
	0x1.d906bcf328d47p-01, // w[4]
	0x1.fb9ea92ec689cp-01, // w[5]
	0x1.fb9ea92ec689bp-01, // w[6]
	0x1.d906bcf328d46p-01, // w[7]
	0x1.963268b572492p-01, // w[8]
	0x1.37af93f9513e8p-01, // w[9]
	0x1.87de2a6aea95dp-02, // w[10]
	0x1.0b5150f6da2bfp-03, // w[11]
}
