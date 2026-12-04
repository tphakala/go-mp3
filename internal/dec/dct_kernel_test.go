package dec

import "testing"

func checkDctII(t *testing.T, in *[576]float32, n int) {
	t.Helper()
	got, whole := guarded(576)
	copy(got, in[:])
	want := *in
	mp3dDctII(got, n)
	mp3dDctIIGo(want[:], n)
	checkGuards(t, "mp3dDctII", whole)
	compareBitExact(t, "mp3dDctII", got, want[:])
}

func TestDctIIParity(t *testing.T) {
	r := gateRNG(9)
	var in [576]float32
	for range 200 {
		amp := float32(40000)
		if r.next()&1 == 0 {
			amp = 1e-37
		}
		for i := range in {
			in[i] = r.float(amp)
		}
		checkDctII(t, &in, 18)
		// Any other column count runs the reference alone: the columns past n
		// stay as they were.
		checkDctII(t, &in, 1+int(r.next()%17))
	}
}

func FuzzDctIIParity(f *testing.F) {
	f.Add(make([]byte, 64))
	f.Fuzz(func(t *testing.T, data []byte) {
		var in [576]float32
		fillFloats(in[:], data)
		checkDctII(t, &in, 18)
	})
}
