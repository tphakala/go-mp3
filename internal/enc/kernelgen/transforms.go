package main

import "math"

// The cosine transforms. All are published fast algorithms written as
// recursions; a kernel holds only the resulting additions, subtractions and
// multiplications, in the order they are created here.

// dct2 is the unnormalized DCT-II, X[k] = sum x[n] cos((2n+1)k pi/2N): the
// even outputs are the half-length DCT-II of the mirrored sums, the odd ones
// the half-length DCT-IV of the differences (K. R. Rao and P. Yip, Discrete
// Cosine Transform, 1990). Lengths 3 and 9 end the recursion.
func (k *kernel) dct2(x []*node) []*node {
	n := len(x)
	switch n {
	case 1:
		return x
	case 3:
		s, d := k.add(x[0], x[2]), k.sub(x[0], x[2])
		return []*node{k.add(s, x[1]), k.scale(d, cosDeg(30)), k.sub(k.scale(s, 0.5), x[1])}
	case 9:
		return k.dct2x9(x)
	}
	s, d := make([]*node, n/2), make([]*node, n/2)
	for i := range n / 2 {
		s[i], d[i] = k.add(x[i], x[n-1-i]), k.sub(x[i], x[n-1-i])
	}
	even, odd := k.dct2(s), k.dct4(d)
	y := make([]*node, n)
	for i := range n / 2 {
		y[2*i], y[2*i+1] = even[i], odd[i]
	}
	return y
}

// dct4 is the unnormalized DCT-IV, X[k] = sum x[n] cos((2n+1)(2k+1) pi/4N),
// from a DCT-II T of the inputs scaled by 2cos((2n+1) pi/4N) and the recurrence
// X[0] = T[0]/2, X[k] = T[k] - X[k-1] (S.-W. Lee, IEEE Trans. Circuits and
// Systems II 48(10), 2001; V. Britanak and K. R. Rao, IEEE Signal Processing
// Letters 8(2), 2001).
func (k *kernel) dct4(x []*node) []*node {
	n := len(x)
	if n == 1 {
		return []*node{k.scale(x[0], cosDeg(45))}
	}
	w := make([]*node, n)
	for i := range n {
		w[i] = k.scale(x[i], 2*math.Cos(float64(2*i+1)*math.Pi/float64(4*n)))
	}
	t := k.dct2(w)
	y := make([]*node, n)
	y[0] = k.scale(t[0], 0.5)
	for i := 1; i < n; i++ {
		y[i] = k.sub(t[i], y[i-1])
	}
	return y
}

// dct3 is the unnormalized DCT-III, x[i] = sum X[k] cos((2i+1)k pi/2N): the
// even inputs through the half-length DCT-III, the odd ones through the
// half-length DCT-IV, joined by one butterfly per output pair (B. G. Lee,
// IEEE Trans. ASSP 32(6), 1984, with the odd half as a DCT-IV instead of the
// secant form, which loses about 10 dB of accuracy in float32).
func (k *kernel) dct3(x []*node) []*node {
	n := len(x)
	if n == 1 {
		return x
	}
	even, odd := make([]*node, n/2), make([]*node, n/2)
	for i := range n / 2 {
		even[i], odd[i] = x[2*i], x[2*i+1]
	}
	a, b := k.dct3(even), k.dct4(odd)
	y := make([]*node, n)
	for i := range n / 2 {
		y[i], y[n-1-i] = k.add(a[i], b[i]), k.sub(a[i], b[i])
	}
	return y
}

// dct2x9 is the 9-point DCT-II with 10 multiplications and 2 halvings. It folds
// around x[4] and uses cos 20 = cos 40 + cos 80 and cos 10 = cos 50 + cos 70
// (degrees) to share products between outputs 2, 4, 8 and 1, 5, 7.
func (k *kernel) dct2x9(x []*node) []*node {
	var s, d [4]*node
	for i := range 4 {
		s[i], d[i] = k.add(x[i], x[8-i]), k.sub(x[i], x[8-i])
	}
	y := make([]*node, 9)

	e := k.add(k.add(s[0], s[2]), s[3])
	f := k.add(s[1], x[4])
	y[0] = k.add(e, f)
	y[6] = k.sub(k.scale(e, 0.5), f)
	h := k.sub(k.scale(s[1], 0.5), x[4])
	p, q, r := k.sub(s[0], s[3]), k.sub(s[0], s[2]), k.sub(s[2], s[3])
	x2 := k.add(k.scale(p, cosDeg(40)), k.scale(q, cosDeg(80)))
	x4 := k.sub(k.scale(q, cosDeg(40)), k.scale(r, cosDeg(80)))
	y[2] = k.add(x2, h)
	y[4] = k.sub(x4, h)
	y[8] = k.sub(k.sub(x2, x4), h)

	g := k.scale(d[1], cosDeg(30))
	u, w, v := k.add(d[0], d[2]), k.add(d[0], d[3]), k.sub(d[2], d[3])
	x1 := k.add(k.scale(u, cosDeg(50)), k.scale(w, cosDeg(70)))
	x5 := k.sub(k.scale(w, cosDeg(50)), k.scale(v, cosDeg(70)))
	y[1] = k.add(x1, g)
	y[5] = k.sub(x5, g)
	y[7] = k.sub(k.sub(x1, x5), g)
	y[3] = k.scale(k.sub(k.sub(d[0], d[2]), d[3]), cosDeg(30))
	return y
}

func cosDeg(d float64) float64 { return math.Cos(d * math.Pi / 180) }
