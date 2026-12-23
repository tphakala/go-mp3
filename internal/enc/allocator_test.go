package enc

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// TestHalfTargetTables compares the literal tables with the formula they were made from.
func TestHalfTargetTables(t *testing.T) {
	for r, rate := range sampleRateHzTable {
		for _, lay := range []*bandLayout{&layoutLong[r], &layoutShort[r]} {
			step, windows := 1, 1 // bands to the next one of the same window
			if lay.short {
				step, windows = 3, 3
			}
			hz := float64(rate) / 2 * float64(windows) / 576
			line := 0
			for b := range lay.nBands {
				want := 0.0
				w := float64(lay.width[b])
				if b < lay.nScf {
					z := tstBark((float64(line)+w)*hz) - tstBark(float64(line)*hz)
					want = (math.Log2(float64(windows)*w/z) + math.Log2(w)) / 2
				}
				if got := lay.halfTarget[b]; math.Abs(got-want) > 1e-12 {
					t.Errorf("%d Hz, short %v, band %d: %v, want %v", rate, lay.short, b, got, want)
				}
				if b%step == step-1 {
					line += lay.width[b]
				}
			}
		}
	}
}

// TestScalefactorsFor requires every band whose exponent the side info can reach to get
// it, and at most what the coarseness of the fields adds, and the coarse scalefac_scale
// only where the fine one does not reach.
func TestScalefactorsFor(t *testing.T) {
	seed := uint64(77)
	r := func(n int) int { return int(testsignal.LCG(&seed) * float64(n)) }
	var coarse, windows, missed int
	for trial := range 20_000 {
		lay := []*bandLayout{&layoutLong[0], &layoutShort[0]}[trial%2]
		spread := 1 + r(130)
		var q [39]int
		coded := false
		for b := range lay.nBands {
			q[b] = 40 + r(spread)
			if r(5) == 0 {
				q[b] = noExponent
			}
			coded = coded || q[b] != noExponent
		}
		var sf scfState
		base, active := scalefactorsFor(&q, lay, &sf)
		if active != coded {
			t.Fatalf("trial %d: active %v for exponents %v", trial, active, q)
		}
		if _, _, ok := chooseScalefacCompress(&sf, 0, lay); !ok {
			t.Fatalf("trial %d: scalefactors %v do not fit their fields", trial, sf)
		}
		coarse += sf.scalefacScale
		needsCoarse, windowReach := false, 0
		if lay.short {
			windowReach = 7 * 8 // the reach of subblock_gain
		}
		slack := 2*sf.scalefacScale + 1 // what rounding up to a scalefactor step can add
		for b := range lay.nBands {
			if q[b] == noExponent {
				continue
			}
			got := base + sf.bandExtraQuarters(b, lay)
			reached := got >= q[b]
			if !reached && b < lay.nScf && (sf.scalefacScale == 0 || sf.scf[b] < scfCap(b, lay)) || !reached && b >= lay.nScf {
				t.Fatalf("trial %d band %d: exponent %d for %d with room left in %+v", trial, b, got, q[b], sf)
			}
			if !reached {
				missed++
			}
			needsCoarse = needsCoarse || b < lay.nScf && q[b] > base+2*scfCap(b, lay)+windowReach
			if b < lay.nScf && sf.scf[b] > 0 && got > q[b]+slack {
				t.Fatalf("trial %d band %d: exponent %d for %d in %+v", trial, b, got, q[b], sf)
			}
		}
		if sf.scalefacScale == 1 && !needsCoarse {
			t.Fatalf("trial %d: the coarse scalefac_scale, though the fine one reaches %v from %d", trial, q, base)
		}
		if sf.subblockGain != [3]int{} {
			windows++
		}
	}
	if coarse == 0 || windows == 0 {
		t.Errorf("scalefac_scale raised %d times, subblock_gain %d times, %d bands out of reach: the sweep misses a case", coarse, windows, missed)
	}
}

// allocFrame gives e a frame to allocate: block types, the windows of a short block that hold
// an attack, spectra of amplitude amp falling
// by tilt dB to the top, thresholds a random 0 to 40 dB below each band's energy, and
// returns the energy of each granule-channel.
func allocFrame(e *Encoder, seed *uint64, amp, tilt float64) (energy [4]float64) {
	for g := range 2 {
		short := testsignal.LCG(seed) < 0.3
		for ch := range e.nch {
			bt := blockLong
			if short {
				bt = blockShort
			}
			lay := layoutFor(bt, e.srIndex)
			e.bt[g][ch], e.gr[g][ch].blockType = bt, bt
			for w := range 3 {
				e.attacks[ch][g][w] = max(0, math.Pow(10, float64(6*testsignal.LCG(seed))-2)) // up to 40 dB
			}
			line := 0
			for b := range lay.nBands {
				sum := 0.0
				for end := line + lay.width[b]; line < end; line++ {
					x := testsignal.LCGSigned(seed) * amp * math.Pow(10, -tilt/20*float64(line)/576)
					e.xr[g][ch][line] = x
					sum += float64(x * x)
				}
				e.xminXr[g][ch][b] = sum * math.Pow(10, -4*testsignal.LCG(seed))
				energy[g*e.nch+ch] += sum
			}
		}
	}
	return energy
}

// TestAllocateBounds requires the codings of a frame to stay within the bits it may spend
// and the fields that describe them, for any spectrum, threshold, block type and fill
// of the reservoir, and renderMainData to write exactly the bits recorded. It
// includes frames near silence at 32 kbps, where the scalefactors alone can be too many.
func TestAllocateBounds(t *testing.T) {
	seed := uint64(2026)
	for _, cfg := range []Config{
		{SampleRate: 48000, Channels: 2, BitrateKbps: 32},
		{SampleRate: 44100, Channels: 1, BitrateKbps: 32},
		{SampleRate: 44100, Channels: 2, BitrateKbps: 128},
		{SampleRate: 32000, Channels: 1, BitrateKbps: 320},
		{SampleRate: 48000, Channels: 2, BitrateKbps: 320},
	} {
		t.Run(fmt.Sprintf("%d_%d_%d", cfg.SampleRate, cfg.BitrateKbps, cfg.Channels), func(t *testing.T) {
			e := mustEncoder(t, cfg)
			nGC := 2 * e.nch
			area, capBytes := mainAreaBytes(e.bitrateIndex, e.srIndex, 0, e.nch), resCapBytes(e.bitrateIndex, e.srIndex, e.nch)
			bare := 0 // frames whose scalefactors had to go
			for trial := range 1500 {
				amp := math.Pow(10, 8*testsignal.LCG(&seed)-8) // a full-scale input reaches about 1
				energy := allocFrame(e, &seed, amp, 100*testsignal.LCG(&seed))
				if trial%4 == 0 {
					e.alloc.fac = -100 + 160*testsignal.LCG(&seed) // where another programme left it
				}
				e.resv.occ = int(testsignal.LCG(&seed) * float64(capBytes+1))
				lo, hi := e.resv.spendBounds(area, capBytes)
				e.allocate(nGC, area, capBytes, lo, hi, energy)
				sum, scaled := 0, false
				for i := range nGC {
					gc := &e.gr[i/e.nch][i%e.nch]
					sum += gc.part23Length
					scaled = scaled || gc.part2Bits > 0
					if gc.ri.bits == 0 && gc.part2Bits > 0 {
						t.Fatalf("trial %d granule-channel %d: %d bits of scalefactors for no line", trial, i, gc.part2Bits)
					}
					if gc.part23Length > maxPart23Length || gc.globalGain > 255 || gc.part23Length != gc.part2Bits+gc.ri.bits {
						t.Fatalf("trial %d granule-channel %d: part2 %d, part3 %d, sum %d, gain %d", trial, i, gc.part2Bits, gc.ri.bits, gc.part23Length, gc.globalGain)
					}
				}
				if sum > hi*8 {
					t.Fatalf("trial %d: %d bits, the frame may spend %d", trial, sum, hi*8)
				}
				if !scaled {
					bare++
				}
				renderMainData(nil, &e.gr, e.nch, 0) // panics when it writes other bits than recorded
			}
			t.Logf("%d frames without scalefactors", bare)
		})
	}
}

// codedNoise returns the quantization noise of every band of granule-channel (g, ch) of
// the frame e coded last.
func codedNoise(e *Encoder, g, ch int) (noise [39]float64) {
	gc := &e.gr[g][ch]
	noiseGranule(&e.xr[g][ch], &gc.ix, gc.globalGain, &gc.sf, gc.lay, &noise)
	return noise
}

// targetSpread returns how far apart the noise-to-target ratios of the frame's bands
// are, in dB, over the bands the target decides: those whose scalefactor is neither 0
// nor at its cap, and that got more than the presence rule asks for. The noise of a band of
// fewer than 12 lines says little about its step. A short block's target is 6 dB lower, and
// lower still in a window that holds an attack.
func targetSpread(e *Encoder) (spread float64, bands int) {
	_, steps := e.alloc.presence()
	low, high := math.Inf(1), math.Inf(-1)
	for i := range 2 * e.nch {
		g, ch := i/e.nch, i%e.nch
		a, gc := &e.alloc.gc[i], &e.gr[g][ch]
		noise := codedNoise(e, g, ch)
		for b := range gc.lay.nScf {
			exponent := quantGainBase - a.base + gc.sf.bandExtraQuarters(b, gc.lay)
			present := a.ls.qMax[b] - peakOffset + steps + 4 // a scalefactor step more
			if s := gc.sf.scf[b]; gc.lay.width[b] < 12 || s == 0 || s == scfCap(b, gc.lay) || exponent <= present {
				continue
			}
			ratio := 10 * (math.Log10(noise[b]) - math.Log10(math.Exp2(gc.lay.halfTarget[b])*math.Sqrt(e.xminXr[g][ch][b])))
			if gc.lay.short {
				rise := 10 * math.Log10(e.attacks[ch][g][gc.lay.win[b]])
				ratio += 6 + min(max(rise-15, 0), 12)
			}
			low, high = min(low, ratio), max(high, ratio)
			bands++
		}
	}
	return high - low, bands
}

// TestShortBlockLess pins how much less noise the windows of a granule-channel get: none in a
// long block, 6 dB in a short one, and up to 12 dB more where an attack rises over 15 dB. In
// an M/S frame the attacks of both channels count for both.
func TestShortBlockLess(t *testing.T) {
	db := func(v float64) float64 { return math.Pow(10, v/10) }
	e := mustEncoder(t, Config{SampleRate: 44100, Channels: 2, BitrateKbps: 128})
	e.attacks[0][1] = attackRise{0, db(14), db(60)}
	e.attacks[1][1] = attackRise{db(21), 0, db(20)}
	left, right := [3]float64{8, 8, 24}, [3]float64{8 + 7.9, 8, 8 + 6.6}
	for _, tc := range []struct {
		name  string
		block int
		ms    bool
		want  [2][3]float64
	}{
		{"long", blockLong, false, [2][3]float64{}},
		{"start", blockStart, true, [2][3]float64{}},
		{"left and right", blockShort, false, [2][3]float64{left, right}},
		{"mid and side", blockShort, true, [2][3]float64{{8 + 7.9, 8, 24}, {8 + 7.9, 8, 24}}},
	} {
		e.bt[1], e.msFrame = [2]int{tc.block, tc.block}, tc.ms
		for ch, want := range tc.want {
			got := e.shortBlockLess(1, ch)
			for w := range want {
				if math.Abs(got[w]-want[w]) > 0.05 {
					t.Errorf("%s, channel %d: %.2f steps, want %.2f", tc.name, ch, got, want)
					break
				}
			}
		}
	}
}

// TestAllocateEvensTheRatio requires the noise of a frame's bands to keep one distance to
// their targets, across granules, block lengths, windows with and without an attack and two
// channels 30 dB apart, to within what the coarser scalefactor step (6 dB) and the closed
// form's error leave: at most 11 dB over 3600 such frames.
func TestAllocateEvensTheRatio(t *testing.T) {
	seed := uint64(11)
	e := mustEncoder(t, Config{SampleRate: 44100, Channels: 2, BitrateKbps: 320})
	area, capBytes := mainAreaBytes(e.bitrateIndex, e.srIndex, 0, e.nch), resCapBytes(e.bitrateIndex, e.srIndex, e.nch)
	worst, bands := 0.0, 0
	for range 60 {
		energy := allocFrame(e, &seed, 0.3, 20)
		for g := range 2 {
			for i := range e.xr[g][1] {
				e.xr[g][1][i] *= 0x1p-5
			}
			for b := range e.xminXr[g][1] {
				e.xminXr[g][1][b] *= 0x1p-10
			}
		}
		lo, hi := e.resv.spendBounds(area, capBytes)
		e.allocate(4, area, capBytes, lo, hi, energy)
		spread, n := targetSpread(e)
		worst, bands = max(worst, spread), bands+n
	}
	t.Logf("%d bands, at most %.1f dB apart in a frame", bands, worst)
	if bands < 1200 {
		t.Errorf("only %d bands compared", bands)
	}
	if worst > 12 {
		t.Errorf("noise-to-target ratios %.1f dB apart in one frame, want at most 12", worst)
	}
}

// encodeFrames encodes n frames of the program at, a sample by channel and position, and
// calls each after every coded frame.
func encodeFrames(t *testing.T, e *Encoder, n int, at func(ch, i int) float64, each func(frame int)) {
	t.Helper()
	frame := 0
	e.frameHook = func() { each(frame); frame++ }
	defer func() { e.frameHook = nil }()
	samples := make([][]float32, e.nch)
	var dst []byte
	for f := range n {
		for ch := range samples {
			samples[ch] = make([]float32, 1152)
			for i := range samples[ch] {
				samples[ch][i] = float32(at(ch, f*1152+i))
			}
		}
		var err error
		if dst, err = e.EncodeFrame(dst[:0], samples); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAllocateKeepsBandsCoded requires every band above 10 kHz of a noise whose spectrum
// falls by 20 dB to the top to be coded, with no gap of more than a frame. A common
// noise-to-mask ratio alone silences them for whole runs of granules at these bitrates
// (at 64 kbps this input does not have the bits either way).
func TestAllocateKeepsBandsCoded(t *testing.T) {
	for _, kbps := range []int{96, 192} {
		e := mustEncoder(t, Config{SampleRate: 44100, Channels: 2, BitrateKbps: kbps})
		noise := colouredNoise()
		silent, granules := 0, 0
		var run [2][39]int
		encodeFrames(t, e, 80, func(ch, _ int) float64 { return noise(ch) }, func(frame int) {
			for i := range 4 {
				gc, ch := &e.gr[i/2][i%2], i%2
				line := 0
				for b := range gc.lay.nBands {
					w := gc.lay.width[b]
					coded := anyNonzero(gc.ix[line : line+w])
					if line >= 262 && !gc.lay.short {
						granules++
						run[ch][b]++
						if coded {
							run[ch][b] = 0
						} else {
							silent++
						}
						if run[ch][b] > 2 {
							t.Errorf("%d kbps frame %d channel %d: band %d silent for %d granules", kbps, frame, ch, b, run[ch][b])
						}
					}
					line += w
				}
			}
		})
		t.Logf("%d kbps: %d of %d bands silent", kbps, silent, granules)
	}
}

// TestAllocateSettles requires the running factor of a steady input to come to rest with
// the reservoir filled, from a value far too high for it, as a loud programme leaves behind.
func TestAllocateSettles(t *testing.T) {
	seed := uint64(4)
	for _, tc := range []struct {
		name string
		cfg  Config
		at   func(ch, i int) float64
	}{
		{"tone", Config{SampleRate: 44100, Channels: 1, BitrateKbps: 128}, func(_, i int) float64 { return 0.5 * math.Sin(2*math.Pi*1000*float64(i)/44100) }},
		{"quiet noise", Config{SampleRate: 44100, Channels: 2, BitrateKbps: 128}, func(int, int) float64 { return 0.003 * testsignal.LCGSigned(&seed) }},
	} {
		e := mustEncoder(t, tc.cfg)
		capBytes := resCapBytes(e.bitrateIndex, e.srIndex, e.nch)
		low, high, fill := math.Inf(1), math.Inf(-1), 0 // over the last 100 frames; fill is a sum
		encodeFrames(t, e, 401, tc.at, func(frame int) {
			if frame == 5 {
				e.alloc.fac = 40
			}
			if frame >= 300 {
				low, high, fill = min(low, e.alloc.fac), max(high, e.alloc.fac), fill+e.resv.occ
			}
		})
		t.Logf("%s: factor %.2f to %.2f, mean reservoir %d of %d", tc.name, low, high, fill/100, capBytes)
		if high-low > 4 {
			t.Errorf("%s: the factor still moves from %.2f to %.2f", tc.name, low, high)
		}
		if 10*fill < 7*100*capBytes {
			t.Errorf("%s: the reservoir holds %d of %d bytes in the mean", tc.name, fill/100, capBytes)
		}
	}
}

// colouredNoise returns a source of independent noise for two channels whose spectrum falls
// by 20 dB to the top (a pole at 0.82).
func colouredNoise() func(ch int) float64 {
	seeds, y := [2]uint64{1, 2}, [2]float64{}
	return func(ch int) float64 {
		y[ch] = float64(0.82*y[ch]) + float64(0.1*testsignal.LCGSigned(&seeds[ch]))
		return y[ch]
	}
}

// anyNonzero reports whether ix holds a coded line.
func anyNonzero(ix []int32) bool {
	return slices.ContainsFunc(ix, func(v int32) bool { return v != 0 })
}

// silentBands counts the bands from first on without a coded line in the frame's long
// granule-channels.
func silentBands(e *Encoder, first int) (silent int) {
	for i := range 2 * e.nch {
		gc := &e.gr[i/e.nch][i%e.nch]
		if gc.lay.short {
			continue
		}
		line := 0
		for b := range gc.lay.nBands {
			w := gc.lay.width[b]
			if b >= first && !anyNonzero(gc.ix[line:line+w]) {
				silent++
			}
			line += w
		}
	}
	return silent
}

// TestAllocatorSurvivesPauses puts pauses into a steady noise: silence from one granule to
// seconds, in one channel or both, and what is nearly silent (a few faint frames, a dithered
// pause, a fade, a very quiet passage). After each, the factor must be near the value it had,
// and the bands above 10 kHz must come out coded, both within a quarter of a second.
func TestAllocatorSurvivesPauses(t *testing.T) {
	const at, settle, after = 30 * 1152, 10, 40
	quiet := uint64(9)
	dither := func(float64) float64 { return math.Round(testsignal.LCGSigned(&quiet)) / 32768 }
	for _, tc := range []struct {
		name   string
		length int
		only   int // the channel the pause is in, -1 for both
		sound  func(part float64) float64
	}{
		{"one granule", 576, -1, nil},
		{"one frame", 1152, -1, nil},
		{"one channel", 20 * 1152, 0, nil},
		{"0.1 s", 4410, -1, nil},
		{"3 s", 3 * 44100, -1, nil},
		{"faint", 3 * 1152, -1, func(float64) float64 { return 1e-6 * testsignal.LCGSigned(&quiet) }},
		{"loud tone", 44100, -1, func(part float64) float64 { return 0.3 * math.Sin(4410*part) }},
		{"dithered", 44100, -1, dither},
		{"fade", 44100, -1, func(part float64) float64 {
			return 0.3 * testsignal.LCGSigned(&quiet) * math.Pow(10, -6*part)
		}},
		{"very quiet", 44100, -1, func(float64) float64 { return 0.0003 * testsignal.LCGSigned(&quiet) }},
	} {
		for _, kbps := range []int{128, 192} {
			e := mustEncoder(t, Config{SampleRate: 44100, Channels: 2, BitrateKbps: kbps})
			noise := colouredNoise()
			program := func(ch, i int) float64 {
				v, part := noise(ch), float64(i-at)/float64(tc.length)
				switch {
				case part < 0 || part >= 1 || tc.only >= 0 && ch != tc.only:
					return v
				case tc.sound == nil:
					return 0
				}
				return tc.sound(part)
			}
			end := (at + tc.length + 1151) / 1152
			before, first, worst, silent := 0.0, 0.0, 0.0, 0
			encodeFrames(t, e, end+after+1, program, func(frame int) {
				switch {
				case frame == at/1152-2:
					before = e.alloc.fac
				case frame == end:
					first = math.Abs(e.alloc.fac - before)
				case frame >= end+settle:
					worst = max(worst, math.Abs(e.alloc.fac-before))
					silent += silentBands(e, 19)
				}
			})
			bands := (after - settle) * 4 * 3
			t.Logf("%s, %d kbps: factor within %.1f of %.1f, %d of %d high bands silent", tc.name, kbps, worst, before, silent, bands)
			// Silence and a few faint frames say little about the program; a second of
			// something else moves the factor, but not for long, and so does half a second
			// of one channel alone.
			if first > 12 && tc.only < 0 && (tc.sound == nil || tc.length < 44100) {
				t.Errorf("%s, %d kbps: the pause moved the factor by %.1f", tc.name, kbps, first)
			}
			if worst > 18 {
				t.Errorf("%s, %d kbps: the factor is still %.1f from its value before the pause", tc.name, kbps, worst)
			}
			if 7*silent > bands { // up to a tenth is usual while the reservoir fills
				t.Errorf("%s, %d kbps: %d of %d bands above 10 kHz silent after the pause", tc.name, kbps, silent, bands)
			}
		}
	}
}

// TestSilenceKeepsTheState requires digital silence to leave the running energy, the offset the
// next search starts from and a factor below that of a new stream alone, to take a factor
// above it back there, and to let the level that masks quieter sound fade.
func TestSilenceKeepsTheState(t *testing.T) {
	const loud = 30
	for _, fac := range []float64{-40, 40} {
		e := mustEncoder(t, Config{SampleRate: 44100, Channels: 2, BitrateKbps: 128})
		noise := colouredNoise()
		var before allocator
		encodeFrames(t, e, loud+50, func(ch, i int) float64 {
			if i < loud*1152 {
				return noise(ch)
			}
			return 0
		}, func(frame int) {
			al := &e.alloc
			switch frame {
			case loud: // the last one with lines
				before.energy, before.offset, before.loud = al.energy, al.offset, al.loud
				if al.offset == 0 {
					t.Fatal("the noise ends at an offset of 0, which a reset one has too")
				}
				return
			case loud + 1:
				al.fac = fac
			}
			if frame < loud {
				return
			}
			if al.energy != before.energy || al.offset != before.offset {
				t.Fatalf("silent frame %d: energy %v and offset %d, want %v and %d", frame, al.energy, al.offset, before.energy, before.offset)
			}
			if before.loud *= loudFade; al.loud != before.loud {
				t.Fatalf("silent frame %d: a masking level of %v, want %v", frame, al.loud, before.loud)
			}
		})
		if want := min(fac, presenceFac); math.Abs(e.alloc.fac-want) > 1 {
			t.Errorf("silence takes the factor from %v to %.1f, want %v", fac, e.alloc.fac, want)
		}
	}
}

// whiteAt is white noise in [-1, 1): the same sample at a position whatever came before.
func whiteAt(ch, i int) float64 {
	x := uint64(i)*0x9E3779B97F4A7C15 + uint64(ch+1)*0xD1B54A32D192ED03
	x = (x ^ x>>29) * 0xBF58476D1CE4E5B9
	return float64(int64(x^x>>32)) / (1 << 63)
}

// gridPrograms are the inputs of the tests that run every rate, bitrate and channel count:
// what drives the allocator to its ends. at is a sample by channel, position and rate.
func gridPrograms() (programs []gridProgram) {
	add := func(name string, at func(ch, i int, rate float64) float64) {
		programs = append(programs, gridProgram{name, at})
	}
	for _, db := range []float64{-120, -100, -80, -60, -40, 0} {
		level := math.Pow(10, db/20)
		add(fmt.Sprintf("noise at %g dB", db), func(ch, i int, _ float64) float64 { return level * whiteAt(ch, i) })
	}
	add("dither", func(ch, i int, _ float64) float64 { return math.Round(whiteAt(ch, i)) / 32768 })
	for _, floor := range []float64{0, 1e-4} {
		add(fmt.Sprintf("bursts over %g", floor), func(ch, i int, _ float64) float64 {
			if i/3000%4 == 0 {
				return 0.5 * whiteAt(ch, i)
			}
			return floor * whiteAt(ch, i)
		})
	}
	for _, level := range []float64{0.5, 1e-6} {
		add(fmt.Sprintf("tone at %g", level), func(_, i int, rate float64) float64 {
			return level * math.Sin(2*math.Pi*1000*float64(i)/rate)
		})
		add(fmt.Sprintf("square at %g", level), func(_, i int, rate float64) float64 {
			return math.Copysign(level, math.Sin(2*math.Pi*440*float64(i)/rate+0.01))
		})
	}
	for _, period := range []int{700, 3001} {
		add(fmt.Sprintf("clicks every %d", period), func(_, i int, _ float64) float64 {
			return 0.5 * float64(max(0, 1-i%period))
		})
	}
	add("one side", func(ch, i int, _ float64) float64 { return whiteAt(ch, i) * float64(1-ch) })
	add("partials", func(ch, i int, _ float64) float64 {
		v := float64(1e-4 * whiteAt(ch, i))
		for h := 1; h < 20; h++ {
			v += float64(0.05 * math.Sin(float64(float64(i*h)*0.031)+float64(ch*h)))
		}
		return v
	})
	add("decaying notes", func(_, i int, _ float64) float64 {
		return 0.6 * math.Exp(-float64(i%12000)/2500) * math.Sin(float64(i)*0.05)
	})
	add("swell", func(ch, i int, _ float64) float64 { return whiteAt(ch, i) * math.Pow(10, 8*(float64(i)/70000-1)) })
	return programs
}

type gridProgram struct {
	name string
	at   func(ch, i int, rate float64) float64
}

// overGrid encodes 60 frames of every grid program at every rate and channel count and the
// given bitrates, and calls each after every coded frame.
func overGrid(t *testing.T, bitrates []int, each func(e *Encoder, name string, frame int)) {
	t.Helper()
	for _, p := range gridPrograms() {
		for _, rate := range sampleRateHzTable {
			for _, channels := range []int{1, 2} {
				for _, kbps := range bitrates {
					e := mustEncoder(t, Config{SampleRate: rate, Channels: channels, BitrateKbps: kbps})
					name := fmt.Sprintf("%s, %d Hz, %d channels, %d kbps", p.name, rate, channels, kbps)
					encodeFrames(t, e, 60, func(ch, i int) float64 { return p.at(ch, i, float64(rate)) }, func(frame int) { each(e, name, frame) })
				}
			}
		}
	}
}

// TestNoFrameMuted requires every frame with a nonzero line in its spectrum to code one, over
// the grid and with a faint click in one channel after noise, which takes codeLoudest: no gain
// codes a line of it within the frame's target.
func TestNoFrameMuted(t *testing.T) {
	muted, first := 0, ""
	check := func(e *Encoder, name string, frame int) {
		signal, coded := false, false
		for i := range 2 * e.nch {
			g, ch := i/e.nch, i%e.nch
			signal = signal || e.xr[g][ch] != [576]float64{}
			coded = coded || e.gr[g][ch].ix != [576]int32{}
		}
		if signal && !coded {
			if muted == 0 {
				first = fmt.Sprintf("%s, frame %d", name, frame)
			}
			muted++
		}
	}
	overGrid(t, []int{32, 40, 48, 56}, check)
	for side := range 2 {
		for _, tc := range []struct{ rate, zeros int }{{48000, 2030}, {48000, 2113}, {44100, 1449}, {44100, 1532}} {
			e := mustEncoder(t, Config{SampleRate: tc.rate, Channels: 2, BitrateKbps: 32})
			name := fmt.Sprintf("click in channel %d, %d Hz, %d samples after noise", side, tc.rate, tc.zeros)
			encodeFrames(t, e, 13, func(ch, i int) float64 {
				switch at := i - 8*1152; {
				case at < 0:
					return whiteAt(ch, i)
				case at == tc.zeros && ch == side:
					return 0.01636
				}
				return 0
			}, func(frame int) { check(e, name, frame) })
		}
	}
	if muted > 0 {
		t.Errorf("%d frames with signal have no coded line, the first in %s", muted, first)
	}
}

// frameCodings returns how often the frame was coded: the most of its granule-channels.
func frameCodings(e *Encoder) (n int) {
	for i := range 2 * e.nch {
		n = max(n, e.alloc.gc[i].codings)
	}
	return n
}

// TestCodingsPerFrame bounds how often a frame is coded, and the mean over each program: the
// time of an encoder that searches for a gain goes there. The first frame has its
// factor to find as well.
func TestCodingsPerFrame(t *testing.T) {
	const most, mostFirst, mostMean = 30, 40, 6.0
	sum, frames := map[string]int{}, map[string]int{}
	worst, worstFirst := 0, 0
	overGrid(t, []int{32, 48, 64, 96, 128, 192, 320}, func(e *Encoder, name string, frame int) {
		n := frameCodings(e)
		limit := most
		if frame == 0 {
			limit, worstFirst = mostFirst, max(worstFirst, n)
		} else {
			worst = max(worst, n)
			program, _, _ := strings.Cut(name, ",")
			sum[program] += n
			frames[program]++
		}
		if n > limit {
			t.Errorf("%s, frame %d: %d codings, want at most %d", name, frame, n, limit)
		}
	})
	t.Logf("at most %d codings, %d in a first frame", worst, worstFirst)
	for program, n := range sum {
		if mean := float64(n) / float64(frames[program]); mean > mostMean {
			t.Errorf("%s: %.1f codings per frame, want at most %.1f", program, mean, mostMean)
		} else {
			t.Logf("%s: %.2f codings per frame", program, mean)
		}
	}
}

// TestSteadyToneCodings bounds the codings of steady tones whose bits jump over the target
// from one gain to the next: the search has to remember on which side of the running
// factor the last frame ended. When it goes by the bits of its last coding alone, it starts
// the wrong way and takes 2.9 codings a frame for the first of them. The last two end near the
// floor of the factor, where a move to a factor of the frame's own has no room: tried in every
// frame, it takes 7 and 4 codings.
func TestSteadyToneCodings(t *testing.T) {
	for _, tc := range []struct {
		cfg       Config
		hz, level float64
	}{
		{Config{SampleRate: 32000, Channels: 2, BitrateKbps: 32}, 1250, 0.5},
		{Config{SampleRate: 48000, Channels: 2, BitrateKbps: 32}, 250, 0.1},
		{Config{SampleRate: 32000, Channels: 2, BitrateKbps: 32}, 6000, 0.25},
		{Config{SampleRate: 32000, Channels: 2, BitrateKbps: 32}, 10000, 0.9},
		{Config{SampleRate: 48000, Channels: 2, BitrateKbps: 48}, 6000, 0.9},
	} {
		e := mustEncoder(t, tc.cfg)
		sum := 0
		encodeFrames(t, e, 251, func(ch, i int) float64 {
			return tc.level * math.Sin(float64(2*math.Pi*tc.hz*float64(i))/float64(tc.cfg.SampleRate)+float64(0.37*float64(ch)))
		}, func(frame int) {
			if frame < 50 {
				return
			}
			sum += frameCodings(e)
		})
		mean := float64(sum) / 200
		t.Logf("%g Hz at %+v: %.2f codings a frame", tc.hz, tc.cfg, mean)
		if mean > 2 {
			t.Errorf("%g Hz at %+v: %.2f codings a frame, want at most 2", tc.hz, tc.cfg, mean)
		}
	}
}

// TestSplit requires a jump over the target to be split between the granule-channels: first
// those without a line in the coarser coding take the finer one, then others, as long as that
// brings the frame closer to the target and keeps it within the limit; and scalefactors
// without a line to count for no bits.
func TestSplit(t *testing.T) {
	coding := func(part2, lines int) keptCoding {
		return keptCoding{gc: granuleCoding{part2Bits: part2, part23Length: part2 + lines, ri: regionInfo{bits: lines}}}
	}
	for _, tc := range []struct {
		name          string
		under, over   [4][2]int // part2 bits and line bits
		target, limit int
		finer         [4]bool
	}{
		{"silent ones first", [4][2]int{{10, 50}, {40, 0}, {10, 50}, {40, 0}}, [4][2]int{{10, 80}, {40, 30}, {10, 80}, {40, 30}}, 260, 400, [4]bool{false, true, false, true}},
		{"then others", [4][2]int{{0, 50}, {40, 0}, {0, 50}, {0, 50}}, [4][2]int{{0, 80}, {40, 20}, {0, 80}, {0, 80}}, 235, 400, [4]bool{true, true, false, false}},
		{"none past the nearer side", [4][2]int{{0, 90}, {0, 90}, {0, 90}, {0, 90}}, [4][2]int{{0, 200}, {0, 200}, {0, 200}, {0, 200}}, 400, 900, [4]bool{}},
		{"none over the limit", [4][2]int{{0, 90}, {0, 90}, {0, 90}, {0, 90}}, [4][2]int{{0, 120}, {0, 120}, {0, 120}, {0, 120}}, 380, 380, [4]bool{}},
		{"a line rather than none", [4][2]int{{40, 0}, {40, 0}, {40, 0}, {40, 0}}, [4][2]int{{40, 100}, {40, 100}, {40, 100}, {40, 100}}, 50, 400, [4]bool{true, false, false, false}},
	} {
		var al allocator
		al.gc = al.store[:]
		var out [4]granuleCoding
		for i := range 4 {
			al.gc[i].gc = &out[i]
			al.gc[i].under, al.gc[i].over = coding(tc.under[i][0], tc.under[i][1]), coding(tc.over[i][0], tc.over[i][1])
		}
		al.split(tc.target, tc.limit)
		for i, finer := range tc.finer {
			want := tc.under[i]
			if finer {
				want = tc.over[i]
			}
			if out[i].ri.bits != want[1] {
				t.Errorf("%s: granule-channel %d has %d line bits, want %d", tc.name, i, out[i].ri.bits, want[1])
			}
		}
	}
}

// TestClickTrainCodings bounds the codings of click trains with a click in every granule. The
// running factor leaves next to none of their bands to code, so a frame is coded at a lower one. To
// go back up from there is futile, and tried in every such frame it takes up to 11 codings.
func TestClickTrainCodings(t *testing.T) {
	for _, rate := range sampleRateHzTable {
		for channels := 1; channels <= 2; channels++ {
			cfg := Config{SampleRate: rate, Channels: channels, BitrateKbps: 40}
			e := mustEncoder(t, cfg)
			sum, most := 0, 0
			encodeFrames(t, e, 251, func(_, i int) float64 { return 0.9 * float64(max(0, 1-i%333)) }, func(frame int) {
				if frame >= 50 {
					n := frameCodings(e)
					sum, most = sum+n, max(most, n)
				}
			})
			if mean := float64(sum) / 200; mean > 5 || most > 10 {
				t.Errorf("%+v: %.2f codings a frame, up to %d, want at most 5 and 10", cfg, mean, most)
			}
		}
	}
}

// TestQuietFramesLeaveBits requires the quiet frames between loud bursts, 36 dB below them, to
// leave the reservoir to the bursts: their frames find 330 of its 511 bytes on average, and 245
// when their factor is lowered as if nothing around them were louder (quietShare).
func TestQuietFramesLeaveBits(t *testing.T) {
	e := mustEncoder(t, Config{SampleRate: 44100, Channels: 2, BitrateKbps: 48})
	bytes, bursts := 0, 0
	encodeFrames(t, e, 401, func(ch, i int) float64 {
		if i%(8*1152) < 1500 {
			return 0.5 * whiteAt(ch, i)
		}
		return 0.008 * whiteAt(ch, i)
	}, func(frame int) {
		if frame >= 100 && e.alloc.level > e.alloc.energy {
			bytes += e.resv.occ
			bursts++
		}
	})
	if mean := bytes / bursts; mean < 290 {
		t.Errorf("a frame of a burst finds %d bytes in the reservoir on average, want at least 290", mean)
	}
}

// TestOnsetKeepsTheFactor requires the frame of a loud onset to be coded at the running factor
// wherever in the frame it falls, over a lead-in 60 dB below it. A quiet granule or channel
// before or beside it asks for nothing, but that is no reason to lower the factor: the onset
// would take bits it did not ask for from the frames after it.
func TestOnsetKeepsTheFactor(t *testing.T) {
	for _, tc := range []struct{ channels, kbps, loud int }{{1, 48, 1}, {2, 64, 1}} {
		lowered := 0
		for step := range 32 {
			e := mustEncoder(t, Config{SampleRate: 44100, Channels: tc.channels, BitrateKbps: tc.kbps})
			onset := 50*1152 + 36*step
			encodeFrames(t, e, 52, func(ch, i int) float64 {
				if i >= onset && ch < tc.loud {
					return whiteAt(ch, i)
				}
				return 0.001 * whiteAt(ch, i)
			}, func(frame int) {
				if frame == 50 && e.alloc.at < e.alloc.fac-3 {
					lowered++
				}
			})
		}
		if lowered > 0 {
			t.Errorf("%d channels, %d kbps: the factor is lowered for %d of 32 onsets", tc.channels, tc.kbps, lowered)
		}
	}
}

// TestScalefactorsComeBack requires a signal that wants its scalefactors to be coded with them,
// from a factor so low that they cost too much: frames coded without them have to bring the
// factor back to where they are affordable. Such a frame counts its distance from the base of
// its own exponents: when it counts from that of the amplified bands, the faint square wave
// leaves 56 of 420 bytes in the reservoir on average, not 323. Most of that signal's frames
// go without scalefactors either way.
func TestScalefactorsComeBack(t *testing.T) {
	bursts := func(ch, i int) float64 {
		if i/200%4 == 0 {
			return 0.5 * whiteAt(ch, i)
		}
		return 1e-4 * whiteAt(ch, i)
	}
	faintSquare := func(_, i int) float64 {
		return math.Copysign(1e-6, math.Sin(2*math.Pi*440*float64(i)/48000+0.01))
	}
	for _, tc := range []struct {
		cfg  Config
		at   func(ch, i int) float64
		most int // frames without scalefactors, of 100
	}{
		{Config{SampleRate: 44100, Channels: 2, BitrateKbps: 48}, bursts, 30},
		{Config{SampleRate: 44100, Channels: 2, BitrateKbps: 64}, bursts, 30},
		{Config{SampleRate: 48000, Channels: 2, BitrateKbps: 32}, faintSquare, 100},
	} {
		e := mustEncoder(t, tc.cfg)
		capBytes := resCapBytes(e.bitrateIndex, e.srIndex, e.nch)
		bare, fill := 0, 0
		encodeFrames(t, e, 201, tc.at, func(frame int) {
			if frame < 100 {
				return
			}
			scaled := false
			for i := range 4 {
				scaled = scaled || e.gr[i/2][i%2].part2Bits > 0
			}
			if !scaled {
				bare++
			}
			fill += e.resv.occ
		})
		if bare > tc.most || fill/100 < capBytes/4 {
			t.Errorf("%d kbps: %d of 100 frames without scalefactors and a mean reservoir of %d bytes, want at most %d and at least %d", tc.cfg.BitrateKbps, bare, fill/100, tc.most, capBytes/4)
		}
	}
}

// TestExponentsZeroThreshold requires a band without a threshold to get the finest exponent
// it can have: the logarithm of a quotient by zero has no value to round.
func TestExponentsZeroThreshold(t *testing.T) {
	seed := uint64(6)
	lay := &layoutLong[0]
	xr := probeSpectrum(&seed, 1, 0.1)
	a := allocGC{xmin: new([39]float64)}
	a.ls.reset(&xr, lay)
	var q [39]int
	a.exponents(0, 1, presenceSteps, &q)
	for b := range lay.nScf {
		if q[b] != a.ls.qMax[b] {
			t.Errorf("band %d: exponent %d, want %d", b, q[b], a.ls.qMax[b])
		}
	}
}

// TestReservoirSwings requires the reservoir to fill on a quiet tone and a burst after it to
// draw on it, with the occupancy within its limits throughout.
func TestReservoirSwings(t *testing.T) {
	seed := uint64(3)
	e := mustEncoder(t, Config{SampleRate: 44100, Channels: 2, BitrateKbps: 128})
	capBytes := resCapBytes(e.bitrateIndex, e.srIndex, e.nch)
	program := func(_, i int) float64 {
		v := 0.05 * math.Sin(2*math.Pi*440*float64(i)/44100)
		if i/1152%20 >= 16 {
			v += float64(0.6 * testsignal.LCGSigned(&seed))
		}
		return v
	}
	high, low := 0, capBytes
	encodeFrames(t, e, 120, program, func(int) {
		if e.resv.occ < 0 || e.resv.occ > capBytes {
			t.Fatalf("occupancy %d of %d", e.resv.occ, capBytes)
		}
		high, low = max(high, e.resv.occ), min(low, e.resv.occ)
	})
	if 10*high < 9*capBytes || 2*low > capBytes {
		t.Errorf("occupancy %d to %d of %d bytes: the reservoir does not fill or is not used", low, high, capBytes)
	}
}

// TestBurstLeavesReservoir requires a frame of a loud burst at a low bitrate to take less than
// three times the bits of a mean frame from the reservoir, so that something is left for the
// frames after it: its demand counts for four times the mean at most, and the budget follows
// 0.8 of what that is over the mean.
func TestBurstLeavesReservoir(t *testing.T) {
	seed := uint64(3)
	e := mustEncoder(t, Config{SampleRate: 48000, Channels: 2, BitrateKbps: 32})
	program := func(_, i int) float64 {
		if i/1152 == 60 {
			return testsignal.LCGSigned(&seed)
		}
		return 0.001 * math.Sin(float64(i)*0.05)
	}
	const mean = 96 - 4 - 32 // bytes of main data: the frame without its header and side information
	var fill [70]int
	encodeFrames(t, e, 71, program, func(frame int) { fill[min(frame, 69)] = e.resv.occ })
	most := 0
	for frame := 59; frame < 65; frame++ {
		most = max(most, fill[frame]-fill[frame+1])
	}
	if most < 2*mean || most > 11*mean/4 {
		t.Errorf("a frame of the burst takes %d bytes from the reservoir, want %d to %d (it held %v)", most, 2*mean, 11*mean/4, fill[59:66])
	}
}

// TestGranuleStateIsSetFresh requires a granule-channel's coding not to depend on what a
// former frame left in it: scfsi, which part2Bits is computed without, and full, also for
// lines so large that no gain below 255 keeps them within the quantizer's range.
func TestGranuleStateIsSetFresh(t *testing.T) {
	lay := &layoutLong[0]
	xr := [576]float64{1e9, -1e9}
	for _, full := range []bool{false, true} {
		gc := granuleCoding{scfsi: 15, lay: lay}
		a := allocGC{gc: &gc, active: true, fit: codingFit{full: full}}
		a.ls.reset(&xr, lay)
		a.setScale(&scfState{})
		a.code(100)
		if gc.scfsi != 0 || gc.globalGain != 255 {
			t.Errorf("full %v: scfsi %d and gain %d, want 0 and 255", full, gc.scfsi, gc.globalGain)
		}
	}
}

// TestCodeLoudestAlwaysCodes requires a line from a flat spectrum even when the bits do not hold
// the first gain that codes any, and from one band alone that they do not hold.
func TestCodeLoudestAlwaysCodes(t *testing.T) {
	var al allocator
	al.gc = al.store[:2]
	var xr [576]float64
	for i := range xr {
		xr[i] = 0.01
	}
	var gcs [2]granuleCoding
	for i := range gcs {
		al.gc[i].gc = &gcs[i]
		al.gc[i].ls.reset(&xr, &layoutLong[0])
	}
	for _, limit := range []int{100, 400, 4000} {
		al.codeLoudest(limit/2, limit)
		if bits := gcs[0].part23Length; bits == 0 || bits > limit || gcs[0].ix == [576]int32{} {
			t.Errorf("limit %d: %d bits", limit, bits)
		}
	}
	clear(xr[:412]) // band 21 at 48 kHz
	al.gc[0].ls.reset(&xr, &layoutLong[1])
	const area = 480 // bits, at 32 kbps stereo
	al.codeLoudest(area/2, area)
	if bits := gcs[0].part23Length; bits > area || gcs[0].ix == [576]int32{} {
		t.Errorf("the top band alone: %d bits", bits)
	}
}

// TestCodeFindsTheFirstFit requires allocGC.code to give the coding of the first gain from
// the one it is asked for on that fits part_2_3_length, for spectra whose bits do not
// fall steadily with the gain, whatever gain it held before and wherever its last
// frame was full.
func TestCodeFindsTheFirstFit(t *testing.T) {
	seed := uint64(8)
	var over, rising, held int
	for trial := range 60 {
		lay := prefixCostLayouts[trial%3] // long
		xr := probeSpectrum(&seed, trial%2, 0.02*math.Pow(10, testsignal.LCG(&seed)))
		var used, fresh granuleCoding
		a := allocGC{gc: &used, active: true}
		used.lay, fresh.lay = lay, lay
		a.ls.reset(&xr, lay)
		a.setScale(&scfState{})
		first, rise := a.ls.minGain, 0
		bits := make([]int, 256)
		for gg := first; gg < 255; gg++ {
			recode(&xr, gg, lay, &fresh)
			bits[gg] = fresh.ri.bits
			if gg > first && bits[gg] > bits[gg-1] {
				rising++
				rise = gg
			}
		}
		if rise > 0 {
			// The scalefactors leave just the bits of the gain below the rise, so that
			// gain fits and the next does not: having asked for the next must not hide it.
			held++
			used.part2Bits = maxPart23Length - bits[rise-1]
			a.code(rise)
			a.code(rise - 1)
			if used.globalGain != rise-1 {
				t.Fatalf("trial %d: code(%d) after code(%d) gave gain %d", trial, rise-1, rise, used.globalGain)
			}
			a.setScale(&scfState{})
		}
		for range 40 {
			gg := first + int(testsignal.LCG(&seed)*60)
			if testsignal.LCG(&seed) < 0.3 { // a new frame, after a full one or not
				a.setScale(&scfState{})
				a.fit.full = testsignal.LCG(&seed) < 0.5
			}
			want := gg
			for bits[want] > maxPart23Length {
				want++
			}
			if want > gg {
				over++
			}
			a.code(gg)
			recode(&xr, want, lay, &fresh)
			if used.globalGain != want || used.ix != fresh.ix || used.part23Length != fresh.ri.bits {
				t.Fatalf("trial %d: code(%d) gave gain %d with %d bits, want %d with %d", trial, gg, used.globalGain, used.part23Length, want, fresh.ri.bits)
			}
		}
	}
	if over == 0 || rising == 0 || held == 0 {
		t.Errorf("%d codings at the field limit, %d gains with more bits than the one below: the sweep misses a case", over, rising)
	}
}
