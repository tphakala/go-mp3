//go:build noasm

package enc

import "math"

func absPow34(dst, src []float32) {
	for i, x := range src[:len(dst):len(src)] {
		a := math.Float32frombits(math.Float32bits(x) &^ (1 << 31))
		dst[i] = sqrt32(float32(a * sqrt32(a)))
	}
}

// sqrt32 is the correctly rounded float32 square root: rounding the float64
// root of a float32 a second time does not change it.
func sqrt32(a float32) float32 { return float32(math.Sqrt(float64(a))) }

func scaleLines(dst, src []float32, s float32) {
	for i, x := range src[:len(dst):len(src)] {
		dst[i] = x * s
	}
}

func maxAbs(x []float64) float64 {
	m := 0.0
	for _, v := range x {
		m = max(m, math.Abs(v))
	}
	return m
}
