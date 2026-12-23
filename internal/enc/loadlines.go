package enc

import "math"

// loadLinesGo prepares the spectrum xr for the rate loop: sgn holds the lines rounded
// to float32, x34 their |x|^(3/4) as sqrt(a*sqrt(a)), and for each of the nBands bands
// (widths in width, all even) top the largest magnitude a and roots the sum of the sqrt(a),
// which the allocator's closed form needs. It is the reference for the kernels and the code
// the other builds run. The lines must be finite.
//
// A band's roots go into eight partial sums, line i of the band into i%8, for as many
// whole eights as it has. The upper four sums are then added to the lower four, the lines
// left over go into those by i%4, and the result is (0+2)+(1+3): the order in
// which the kernels' lanes add.
func loadLinesGo(xr *[576]float64, width *[39]int, nBands int, sgn, x34 *[576]float32, top, roots *[40]float32) {
	i := 0
	for b := range nBands {
		var m float32
		var s [8]float32
		// load prepares line i and adds its root to partial sum j.
		load := func(j int) {
			x := float32(xr[i])
			a := math.Float32frombits(math.Float32bits(x) &^ (1 << 31))
			r := sqrt32(a)
			sgn[i], x34[i] = x, sqrt32(float32(a*r))
			m = max(m, a)
			s[j] += r
			i++
		}
		eights := width[b] &^ 7
		for j := range eights {
			load(j & 7)
		}
		for j := range 4 {
			s[j] += s[j+4]
		}
		for j := range width[b] - eights {
			load(j & 3)
		}
		top[b], roots[b] = m, (s[0]+s[2])+(s[1]+s[3])
	}
}

// sqrt32 is the correctly rounded float32 square root: rounding the float64
// root of a float32 a second time does not change it.
func sqrt32(a float32) float32 { return float32(math.Sqrt(float64(a))) }
