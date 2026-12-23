//go:build !noasm

package enc

import "github.com/tphakala/simd/f32"

// These are the generic vector steps the rate loop's preparation needs, from
// simd on this build and in plain Go in lines_noasm.go, with the same bits when no
// value is NaN. They panic when src is shorter than dst.

// absPow34 writes |src|^(3/4) as sqrt(a*sqrt(a)) in float32.
func absPow34(dst, src []float32) { f32.AbsPow34(dst, src[:len(dst):len(src)]) }

// scaleLines writes src times s.
func scaleLines(dst, src []float32, s float32) { f32.Scale(dst, src[:len(dst):len(src)], s) }
