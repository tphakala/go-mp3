package enc

// This file is psychoacoustic model 2 (ISO/IEC 11172-3 D.2.4; Brandenburg and
// Stoll, JAES 42(10), 1994; Painter and Spanias, Proc. IEEE 88(4), 2000) for
// long blocks, and its history-free form for short ones. It runs in float32 on
// the kernels kernelgen writes; their descriptions (kernelgen/kernels.go) name
// the annex's steps. Every constant comes from the literal tables, every
// product is rounded before it is added, and additions run in a fixed order, so
// the output is the same on every architecture.

// Row lengths of the model's arrays: the bins of a long and a short window and
// the partitions of each, padded to whole vectors. Energies, weights and line
// counts are zero in the padding; the thresholds hold any positive value there.
const (
	specLn  = 520
	specLnS = 136
	partLn  = 64
	partLnS = 48
)

// The model runs on samples scaled by psyScale, and so on energies scaled by
// its square. An exact power of two changes no result, but it keeps the squared
// prediction errors of weak bins out of float32's subnormal numbers, which x86
// computes very slowly. The windows and the thresholds in quiet carry the scale
// in, the shares of the scalefactor bands take it out again.
const (
	psyScale       = 0x1p45
	psyEnergyScale = psyScale * psyScale
)

// psyNbInit starts the threshold history: so large that the pre-echo limit does
// not bind before there is a granule to compare with, and still finite twice.
const psyNbInit = 0x1p120

// psyNmtDB is how far below noise its masking threshold lies, in dB; for tones
// kernelgen's psyThreshold adds up to 10 dB. psyNoiseRatio is the same as a power
// ratio.
const psyNmtDB = 5.5

var psyNoiseRatio = pexp2(-psyNmtDB * psyLog2TenOver10)

// psyWindow and psyWindowShort are the Hann windows with a mean square of 1,
// times psyScale.
var psyWindow, psyWindowShort = func() (long [1024]float32, short [256]float32) {
	const norm = 0x1.a20bd700c2c3ep+00 // sqrt(8/3)
	for i := range long {
		long[i] = float32(0.5 * norm * psyScale * (1 - cosTurn(i)))
	}
	for i := range short {
		short[i] = long[4*i]
	}
	return long, short
}()

// psyGeometry is what the tables of psytables.go hold for long and for short
// windows alike.
type psyGeometry struct {
	partOfBin, partOfMdctLine     []uint8
	widths                        []int     // MDCT lines of each scalefactor band
	lines, mdctLines, quiet, norm []float64 // by partition
	sprd                          func(b, bb int) float64
}

func psyLongGeometry(rate int) *psyGeometry {
	t := &psyRateTables[rate]
	n := t.nParts
	return &psyGeometry{t.partOfLine[:], t.partOfMdctLine[:], sfbWidthsLong[rate][:], t.lines[:n], t.mlines[:n], t.qthr[:n], t.norm[:n],
		func(b, bb int) float64 { return t.sprd[b][bb] }}
}

func psyShortGeometry(rate int) *psyGeometry {
	t := &psyShortTables[rate]
	n := t.nParts
	return &psyGeometry{t.partOfLine[:], t.partOfBand[:], sfbWidthsShort[rate][:], t.lines[:n], t.mlines[:n], t.qthr[:n], t.norm[:n],
		func(b, bb int) float64 { return t.sprd[b][bb] }}
}

// psyKernelTables is a psyGeometry in the form the kernels read, in rows of
// partLn or partLnS values.
type psyKernelTables struct {
	first  []int       // bin at which each partition starts, and the bin count
	sprd   []float32   // spreading: row bb is the share of partition bb in each partition
	weight []float32   // normalization of the spreading times psyNoiseRatio
	quiet  []float32   // threshold in quiet
	lines  []float32   // bins of each partition
	bands  [][]psyPart // partitions that share MDCT lines with each scalefactor band
}

// psyPart is the share of a partition's energy or threshold that belongs to a
// scalefactor band: the share of the partition's MDCT lines that lie in it.
type psyPart struct {
	part  int
	share float64
}

var psyLongKernelTables, psyShortKernelTables = func() (long, short [3]psyKernelTables) {
	for rate := range long {
		long[rate] = newPsyKernelTables(partLn, psyLongGeometry(rate))
		short[rate] = newPsyKernelTables(partLnS, psyShortGeometry(rate))
	}
	return long, short
}()

func newPsyKernelTables(row int, g *psyGeometry) psyKernelTables {
	t := psyKernelTables{
		sprd:   make([]float32, row*row),
		weight: make([]float32, row),
		quiet:  make([]float32, row),
		lines:  make([]float32, row),
	}
	for b := range t.quiet {
		t.quiet[b] = 1 // a divisor, also in the padding
	}
	for b, quiet := range g.quiet {
		t.weight[b] = float32(g.norm[b] * psyNoiseRatio)
		t.quiet[b] = float32(quiet * psyEnergyScale)
		t.lines[b] = float32(g.lines[b])
		for bb := range g.quiet {
			t.sprd[bb*row+b] = float32(g.sprd(b, bb))
		}
	}

	for i, b := range g.partOfBin {
		if int(b) == len(t.first) {
			t.first = append(t.first, i)
		}
	}
	t.first = append(t.first, len(g.partOfBin))

	line := 0
	for _, width := range g.widths {
		count := make([]int, len(g.lines))
		for _, b := range g.partOfMdctLine[line : line+width] {
			count[b]++
		}
		line += width
		var band []psyPart
		for b, c := range count {
			if c > 0 {
				band = append(band, psyPart{b, float64(c) / g.mdctLines[b] / psyEnergyScale})
			}
		}
		t.bands = append(t.bands, band)
	}
	return t
}

// sumPartitions adds the values x of each partition's bins to sumX, and the
// values y of the same bins to sumY. Four sums of each run side by side while
// four bins are left.
func (t *psyKernelTables) sumPartitions(x, y, sumX, sumY []float32) {
	parts := len(t.first) - 1
	for b := range parts {
		x, y := x[t.first[b]:t.first[b+1]], y[t.first[b]:t.first[b+1]]
		var s0, s1, s2, s3, u0, u1, u2, u3 float32
		for ; len(x) >= 4 && len(y) >= 4; x, y = x[4:], y[4:] {
			s0 += x[0]
			s1 += x[1]
			s2 += x[2]
			s3 += x[3]
			u0 += y[0]
			u1 += y[1]
			u2 += y[2]
			u3 += y[3]
		}
		s, u := (s0+s1)+(s2+s3), (u0+u1)+(u2+u3)
		for i, v := range x {
			s += v
			u += y[i]
		}
		sumX[b], sumY[b] = s, u
	}
	clear(sumX[parts:])
	clear(sumY[parts:])
}

// toBands distributes the partitions' energies e and thresholds nb over the
// scalefactor bands, band s to entry s*stride of en and xmin. The totals stay
// the same.
func (t *psyKernelTables) toBands(e, nb []float32, en, xmin []float64, stride int) {
	for s, band := range t.bands {
		var x, y float64
		for _, p := range band {
			x += float64(float64(e[p.part]) * p.share)
			y += float64(float64(nb[p.part]) * p.share)
		}
		en[s*stride], xmin[s*stride] = x, y
	}
}

// sum64 adds the values of v.
func sum64[T float32 | float64](v []T) (s float64) {
	for _, x := range v {
		s += float64(x)
	}
	return s
}

// PsyOut is one granule-channel's psychoacoustic model output over the 22
// long scalefactor bands of the current sample rate. Xmin is the allowed
// noise energy per band (what the allocator derives the band's target from), En the
// model's signal energy per band, and PE the perceptual entropy in BITS
// (Johnston's convention: line counts times log2 of the energy-to-threshold
// ratio), so the block-switch decision can compare against the literature's
// absolute thresholds (about 1800 bits) directly.
type PsyOut struct {
	Xmin [22]float64
	En   [22]float64
	PE   float64

	// XminS, EnS, and PES are the short-path counterparts, written only by
	// analyzeShort. Coding order: band b = 3*sfb + w for short sfb 0..12 and
	// window 0..2 (blocktypes.go's bandLayout convention), so XminS and EnS
	// drop straight into a short granule's bandLayout without reordering.
	XminS [39]float64
	EnS   [39]float64
	PES   float64
}

// psyHistory is what the long-block model of one representation remembers.
type psyHistory struct {
	// spectra holds the last two granules' spectra as rows of unit phasors
	// (real, imaginary) and magnitudes, spectra[newest] the last one's; the
	// third takes the next granule's.
	spectra [3][3 * specLn]float32
	newest  int
	// nb[last] is the last granule's thresholds; the other takes the next one's.
	nb   [2][partLn]float32
	last int
}

// PsyModel is the psychoacoustic model of one stream: the history of up to four
// representations (repL, repR, repM, repS) and the scratch they share. Not safe
// for concurrent use; allocation-free after Reset.
type PsyModel struct {
	fft, fftShort *realFFT // built by the first Reset and kept
	srIndex       int
	history       [4]psyHistory

	// The current granule's spectra by representation, a row of real and one of
	// imaginary parts each; of the three short windows for spectraShort.
	spectra      [4][2 * specLn]float32
	spectraShort [4][3][2 * specLnS]float32

	// Scratch of one analysis.
	energy  [2 * specLn]float32 // bins' energies, then weighted by their unpredictability
	e       [2 * partLn]float32 // the same per partition
	bits    [partLn]float32
	nbShort [partLnS]float32
}

// Reset prepares the model for a fresh stream at srIndex (0 = 44100,
// 1 = 48000, 2 = 32000, the project's srIndex order). Only the transforms, which
// hold nothing of the stream, are kept.
func (p *PsyModel) Reset(srIndex int) {
	fft, fftShort := p.fft, p.fftShort
	if fft == nil {
		fft, fftShort = newRealFFT(1024), newRealFFT(256)
	}
	*p = PsyModel{srIndex: srIndex}
	p.fft, p.fftShort = fft, fftShort
	for rep := range p.history {
		nb := &p.history[rep].nb[0]
		for b := range nb {
			nb[b] = psyNbInit
		}
	}
}

// AnalyzeGranule runs the long-block and the short-block analysis on one channel
// alone, as repL, and fills all of out. pcm is centered on the samples the
// granule's MDCT codes (see analyze).
func (p *PsyModel) AnalyzeGranule(pcm *[1024]float32, out *PsyOut) {
	p.analyze(pcm, nil, [4]bool{repL: true}, true, [4]*PsyOut{repL: out})
}

// analyze runs the analysis of one granule: of repL alone when r is nil, else of
// all four representations. M and S come from the spectra of L and R, since the
// transform is linear. The long-block analysis carries history from granule to
// granule, so analyze must see every granule in stream order. The short-block one
// has none and runs only for the representations named in short; the others keep
// their short-path outputs. The perceptual entropies are computed when entropy is
// set, and are 0 otherwise.
//
// l and r are 1024 samples of the two channels, in [-1, 1], oldest first, with
// the center of the samples the granule's MDCT codes (mdctCenter) in their
// middle.
func (p *PsyModel) analyze(l, r *[1024]float32, short [4]bool, entropy bool, out [4]*PsyOut) {
	p.transform(repL, l)
	if short[repL] || short[repM] || short[repS] {
		p.transformShort(repL, l)
	}
	reps := 1
	if r != nil {
		reps = 4
		p.transform(repR, r)
		s := &p.spectra
		psyMidSide(&s[repL], &s[repR], &s[repM], &s[repS])
		if short[repR] || short[repM] || short[repS] {
			p.transformShort(repR, r)
		}
		if short[repM] || short[repS] {
			s := &p.spectraShort
			for w := range 3 {
				psyMidSideShort(&s[repL][w], &s[repR][w], &s[repM][w], &s[repS][w])
			}
		}
	}
	for rep := range reps {
		p.analyzeLong(rep, entropy, out[rep])
		if short[rep] {
			p.analyzeShort(rep, entropy, out[rep])
		}
	}
}

// transform computes representation rep's spectrum of pcm.
func (p *PsyModel) transform(rep int, pcm *[1024]float32) {
	s := &p.spectra[rep]
	p.fft.Forward(s[:513], s[specLn:specLn+513], pcm[:], psyWindow[:])
}

// transformShort computes representation rep's spectra of the granule's three
// short windows, of which window w is centered 192*(w-1) samples from the middle
// of pcm, as the MDCT's short windows are.
func (p *PsyModel) transformShort(rep int, pcm *[1024]float32) {
	for w := range 3 {
		s := &p.spectraShort[rep][w]
		p.fftShort.Forward(s[:129], s[specLnS:specLnS+129], pcm[512+192*(w-1)-128:][:256], psyWindowShort[:])
	}
}

// analyzeLong runs the long-block analysis on representation rep's spectrum and
// fills out.Xmin, out.En and, when entropy is set, out.PE.
func (p *PsyModel) analyzeLong(rep int, entropy bool, out *PsyOut) {
	t, h := &psyLongKernelTables[p.srIndex], &p.history[rep]
	before, next := (h.newest+2)%3, (h.newest+1)%3
	psyUnpredict(&p.spectra[rep], &h.spectra[h.newest], &h.spectra[before], &h.spectra[next], &p.energy)
	h.newest = next
	t.sumPartitions(p.energy[:specLn], p.energy[specLn:], p.e[:partLn], p.e[partLn:])

	prev, nb := &h.nb[h.last], &h.nb[h.last^1]
	psyThreshold(&p.e, (*[psyMaxParts * partLn]float32)(t.sprd), (*[partLn]float32)(t.weight), (*[partLn]float32)(t.quiet), prev, nb)
	h.last ^= 1

	e := (*[partLn]float32)(p.e[:])
	t.toBands(e[:], nb[:], out.En[:], out.Xmin[:], 1)
	out.PE = 0
	if entropy {
		psyEntropy(e, nb, (*[partLn]float32)(t.lines), &p.bits)
		out.PE = sum64(p.bits[:])
	}
}

// analyzeShort runs the short-block analysis on the spectra of representation
// rep's three short windows and fills out.XminS, out.EnS and, when entropy
// is set, out.PES. It keeps
// nothing between calls: that a granule is coded short is itself the answer to
// a pre-echo, so there is no threshold history either.
func (p *PsyModel) analyzeShort(rep int, entropy bool, out *PsyOut) {
	t := &psyShortKernelTables[p.srIndex]
	energy, e := (*[specLnS]float32)(p.energy[:]), (*[partLnS]float32)(p.e[:])
	nb, bits := &p.nbShort, (*[partLnS]float32)(p.bits[:])
	out.PES = 0
	for w := range 3 {
		psyEnergyShort(&p.spectraShort[rep][w], energy)
		t.sumPartitions(energy[:], energy[:], e[:], e[:]) // there is only one row to sum
		psyThresholdShort(e, (*[psyMaxPartsS * partLnS]float32)(t.sprd), (*[partLnS]float32)(t.weight), (*[partLnS]float32)(t.quiet), nb)
		t.toBands(e[:], nb[:], out.EnS[w:], out.XminS[w:], 3)
		if entropy {
			psyEntropyShort(e, nb, (*[partLnS]float32)(t.lines), bits)
			out.PES += sum64(bits[:])
		}
	}
}
