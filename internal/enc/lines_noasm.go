//go:build noasm

package enc

import "math"

func absPow34(dst, src []float32) {
	for i, x := range src[:len(dst):len(src)] {
		a := math.Float32frombits(math.Float32bits(x) &^ (1 << 31))
		dst[i] = sqrt32(float32(a * sqrt32(a)))
	}
}

func scaleLines(dst, src []float32, s float32) {
	for i, x := range src[:len(dst):len(src)] {
		dst[i] = x * s
	}
}
