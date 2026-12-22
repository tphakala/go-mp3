package enc

// This file is psychoacoustic model 2 (ISO/IEC 11172-3 D.2.4; Brandenburg and
// Stoll, JAES 42(10), 1994; Painter and Spanias, Proc. IEEE 88(4), 2000) for
// long blocks, and its history-free form for short ones. It runs in float32 on
// the kernels kernelgen writes; their descriptions (kernelgen/kernels.go) name
// the annex's steps. Every constant comes from the literal tables, every
// product is rounded before it is added, and additions run in a fixed order, so
// the output is the same on every architecture.

// Row lengths of the model's arrays: the bins of a long and a short window and
// the partitions of each, padded to whole vectors. The padding is always zero.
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

// psyNmtDB is how far below noise its masking threshold lies, in dB.
const psyNmtDB = 5.5

// psyShortBC is the ratio of threshold to masker in a short block. A single
// 256-point spectrum has no history to estimate a tonality from, so everything
// counts as noise.
var psyShortBC = pexp2(-psyNmtDB * psyLog2TenOver10)

var psyWindow, psyWindowShort = func() (long [1024]float32, short [256]float32) {
	for i, w := range hannWindow1024 {
		long[i] = float32(w * psyScale)
	}
	for i, w := range hannWindow256 {
		short[i] = float32(w * psyScale)
	}
	return long, short
}()

// psyTables is one sample rate's geometry (psytables.go), for long or for short
// windows, in the form the kernels read. row is partLn or partLnS.
type psyTables struct {
	first  []int       // bin at which each partition starts, and the bin count
	sprd   []float32   // spreading: row bb is the share of partition bb in each partition
	weight []float32   // normalization of the spreading, for short windows times psyShortBC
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

var psyLongTables, psyShortWinTables = func() (long, short [3]psyTables) {
	for r := range psyRateTables {
		t := &psyRateTables[r]
		long[r] = newPsyTables(partLn, t.partOfLine[:], t.partOfMdctLine[:], sfbWidthsLong[r][:], t.lines[:], t.mlines[:],
			t.qthr[:], t.norm[:], 1, func(b, bb int) float64 { return t.sprd[b][bb] })
	}
	for r := range psyShortTables {
		t := &psyShortTables[r]
		short[r] = newPsyTables(partLnS, t.partOfLine[:], t.partOfBand[:], sfbWidthsShort[r][:], t.lines[:], t.mlines[:],
			t.qthr[:], t.norm[:], psyShortBC, func(b, bb int) float64 { return t.sprd[b][bb] })
	}
	return long, short
}()

func newPsyTables(row int, partOfBin, partOfMdctLine []uint8, widths []int, lines, mdctLines, quiet, norm []float64,
	ratio float64, sprd func(b, bb int) float64) psyTables {
	t := psyTables{
		sprd:   make([]float32, row*row),
		weight: make([]float32, row),
		quiet:  make([]float32, row),
		lines:  make([]float32, row),
	}
	for i, b := range partOfBin {
		if int(b) == len(t.first) {
			t.first = append(t.first, i)
		}
	}
	parts := len(t.first)
	t.first = append(t.first, len(partOfBin))

	for b := range row {
		if b >= parts {
			t.quiet[b] = 1 // a divisor
			continue
		}
		t.weight[b] = float32(norm[b] * ratio)
		t.quiet[b] = float32(quiet[b] * psyEnergyScale)
		t.lines[b] = float32(lines[b])
		for bb := range parts {
			t.sprd[bb*row+b] = float32(sprd(b, bb))
		}
	}

	line := 0
	for _, width := range widths {
		count := make([]int, parts)
		for _, b := range partOfMdctLine[line : line+width] {
			count[b]++
		}
		line += width
		var band []psyPart
		for b, c := range count {
			if c > 0 {
				band = append(band, psyPart{b, float64(c) / mdctLines[b] / psyEnergyScale})
			}
		}
		t.bands = append(t.bands, band)
	}
	return t
}

// sumPartitions adds the bins of each partition. Four sums run side by side
// while four bins are left.
func (t *psyTables) sumPartitions(bins, sums []float32) {
	parts := len(t.first) - 1
	for b := range parts {
		v := bins[t.first[b]:t.first[b+1]]
		var s float32
		if len(v) >= 4 {
			var s1, s2, s3 float32
			for ; len(v) >= 4; v = v[4:] {
				s += v[0]
				s1 += v[1]
				s2 += v[2]
				s3 += v[3]
			}
			s = (s + s1) + (s2 + s3)
		}
		for _, x := range v {
			s += x
		}
		sums[b] = s
	}
	clear(sums[parts:])
}

// repeatEach writes each value four times, the form in which the threshold
// kernels take a partition's energy.
func repeatEach(dst, src []float32) {
	dst = dst[:4*len(src)]
	for i, v := range src {
		q := (*[4]float32)(dst[4*i:])
		q[0], q[1], q[2], q[3] = v, v, v, v
	}
}

// toBands distributes the partitions' energies e and thresholds nb over the
// scalefactor bands, band s to entry s*stride of en and xmin. The totals stay
// the same.
func (t *psyTables) toBands(e, nb []float32, en, xmin []float64, stride int) {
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
func sum64(v []float32) (s float64) {
	for _, x := range v {
		s += float64(x)
	}
	return s
}

// PsyOut is one granule-channel's psychoacoustic model output over the 22
// long scalefactor bands of the current sample rate. Xmin is the allowed
// noise energy per band (the outer loop's distortion target), En the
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
// for concurrent use; AnalyzeGranule and the encoder's use are allocation-free
// after Reset.
type PsyModel struct {
	fft, fftShort *realFFT // built by the first Reset and kept
	srIndex       int
	history       [4]psyHistory

	// The current granule's spectra by representation, a row of real and one of
	// imaginary parts each; of the three short windows for spectraShort.
	spectra      [4][2 * specLn]float32
	spectraShort [4][3][2 * specLnS]float32

	// Scratch of one analysis.
	energy   [2 * specLn]float32 // bins' energies, then weighted by their unpredictability
	e, ct    [partLn]float32     // the same per partition
	repeated [2 * 4 * partLn]float32
	bits     [partLn]float32
	nbShort  [partLnS]float32
}

// Reset prepares the model for a fresh stream at srIndex (0 = 44100,
// 1 = 48000, 2 = 32000, the project's srIndex order).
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

// transform computes representation rep's spectrum of the 1024 samples pcm.
func (p *PsyModel) transform(rep int, pcm *[1024]float32) {
	s := &p.spectra[rep]
	p.fft.Forward(s[:513], s[specLn:specLn+513], pcm[:], psyWindow[:])
}

// transformShort computes representation rep's spectra of the granule's three
// short windows. pcm is centered on the granule, whose first sample is
// pcm[224]; window w is centered 192w-32 samples after that.
func (p *PsyModel) transformShort(rep int, pcm *[1024]float32) {
	for w := range 3 {
		s := &p.spectraShort[rep][w]
		p.fftShort.Forward(s[:129], s[specLnS:specLnS+129], pcm[224+192*w-32-128:][:256], psyWindowShort[:])
	}
}

// midSide and midSideShort derive the spectra of repM and repS from those of
// repL and repR.
func (p *PsyModel) midSide() {
	s := &p.spectra
	psyMidSide(&s[repL], &s[repR], &s[repM], &s[repS])
}

func (p *PsyModel) midSideShort() {
	s := &p.spectraShort
	for w := range 3 {
		psyMidSideShort(&s[repL][w], &s[repR][w], &s[repM][w], &s[repS][w])
	}
}

// AnalyzeGranule runs the long-block and the short-block analysis on a
// 1024-sample window of one channel's PCM (in [-1, 1], oldest first) and fills
// all of out. The encoder does not call it: it shares transforms between
// representations and leaves out short analyses nobody reads
// (Encoder.analyzePsy).
//
// pcm is CENTERED on the granule (design decision 11, increment 7): the
// granule's own 576 samples occupy pcm[224:800), with 224 samples of
// history before them and 224 samples of lookahead after.
func (p *PsyModel) AnalyzeGranule(pcm *[1024]float32, out *PsyOut) {
	p.transform(repL, pcm)
	p.analyzeLong(repL, out)
	p.transformShort(repL, pcm)
	p.analyzeShort(repL, out)
}

// analyzeLong runs the long-block analysis on representation rep's spectrum: it
// fills out.Xmin, out.En and out.PE, leaving out's short-path fields untouched.
// It carries history from one granule to the next, so it must run once on every
// granule in stream order.
func (p *PsyModel) analyzeLong(rep int, out *PsyOut) {
	t, h := &psyLongTables[p.srIndex], &p.history[rep]
	before, next := (h.newest+2)%3, (h.newest+1)%3
	psyUnpredict(&p.spectra[rep], &h.spectra[h.newest], &h.spectra[before], &h.spectra[next], &p.energy)
	h.newest = next

	t.sumPartitions(p.energy[:specLn], p.e[:])
	t.sumPartitions(p.energy[specLn:], p.ct[:])
	repeatEach(p.repeated[:], p.e[:])
	repeatEach(p.repeated[4*partLn:], p.ct[:])

	prev, nb := &h.nb[h.last], &h.nb[h.last^1]
	psyThreshold(&p.repeated, (*[partLn * partLn]float32)(t.sprd), (*[partLn]float32)(t.weight), (*[partLn]float32)(t.quiet), prev, nb)
	h.last ^= 1

	t.toBands(p.e[:], nb[:], out.En[:], out.Xmin[:], 1)
	psyEntropy(&p.e, nb, (*[partLn]float32)(t.lines), &p.bits)
	out.PE = sum64(p.bits[:])
}

// analyzeShort runs the short-block analysis on the spectra of representation
// rep's three short windows and fills out.XminS, out.EnS and out.PES. It keeps
// nothing between calls: that a granule is coded short is itself the answer to
// a pre-echo, so there is no threshold history either.
func (p *PsyModel) analyzeShort(rep int, out *PsyOut) {
	t := &psyShortWinTables[p.srIndex]
	energy, repeated := (*[specLnS]float32)(p.energy[:]), (*[4 * partLnS]float32)(p.repeated[:])
	e, nb, bits := (*[partLnS]float32)(p.e[:]), &p.nbShort, (*[partLnS]float32)(p.bits[:])
	out.PES = 0
	for w := range 3 {
		psyEnergyShort(&p.spectraShort[rep][w], energy)
		t.sumPartitions(energy[:], e[:])
		repeatEach(repeated[:], e[:])
		psyThresholdShort(repeated, (*[partLnS * partLnS]float32)(t.sprd), (*[partLnS]float32)(t.weight), (*[partLnS]float32)(t.quiet), nb)
		t.toBands(e[:], nb[:], out.EnS[w:], out.XminS[w:], 3)
		psyEntropyShort(e, nb, (*[partLnS]float32)(t.lines), bits)
		out.PES += sum64(bits[:])
	}
}
