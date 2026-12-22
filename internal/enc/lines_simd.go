//go:build !noasm

package enc

import (
	"github.com/tphakala/simd/f32"
	"github.com/tphakala/simd/f64"
)

// These are the generic vector steps the rate loop's preparation needs, from
// simd on this build and in plain Go in lines_noasm.go, with the same bits when no
// value is NaN. Those that take a src panic when it is shorter than dst.

// absPow34 writes |src|^(3/4) as sqrt(a*sqrt(a)) in float32.
func absPow34(dst, src []float32) { f32.AbsPow34(dst, src[:len(dst):len(src)]) }

// scaleLines writes src times s.
func scaleLines(dst, src []float32, s float32) { f32.Scale(dst, src[:len(dst):len(src)], s) }

// maxAbs returns the largest magnitude of x.
func maxAbs(x []float64) float64 { return f64.MaxAbs(x) }
