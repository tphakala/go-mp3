package dec

// gSec mirrors upstream mp3d_DCT_II's static const g_sec[24]
// (tools/oracle/minimp3.h:1276-1278): the DCT-II butterfly rotation
// coefficients. Every literal is f-suffixed in the pin, so there is no
// double promotion; the values live here (not tables.go) because they are
// used only by the DCT-II (mp3dDctIIGo and the kernels in dct_kernel_*),
// exactly as the pin scopes them to that function.
var gSec = [24]float32{
	10.19000816, 0.50060302, 0.50241929, 3.40760851, 0.50547093, 0.52249861,
	2.05778098, 0.51544732, 0.56694406, 1.48416460, 0.53104258, 0.64682180,
	1.16943991, 0.55310392, 0.78815460, 0.97256821, 0.58293498, 1.06067765,
	0.83934963, 0.62250412, 1.72244716, 0.74453628, 0.67480832, 5.10114861,
}

// gWin mirrors upstream mp3d_synth's static const g_win[]
// (tools/oracle/minimp3.h:1482-1498): the 15x16 synthesis window
// coefficients, one 16-value row per iteration of the window loops
// (synthLoopStereo, synthLoopMono). The pin declares them as float via
// unsuffixed integer literals; each value is a small integer exactly
// representable in float32, so the Go untyped constants convert without loss
// and there is no double promotion.
var gWin = [15 * 16]float32{
	-1, 26, -31, 208, 218, 401, -519, 2063, 2000, 4788, -5517, 7134, 5959, 35640, -39336, 74992,
	-1, 24, -35, 202, 222, 347, -581, 2080, 1952, 4425, -5879, 7640, 5288, 33791, -41176, 74856,
	-1, 21, -38, 196, 225, 294, -645, 2087, 1893, 4063, -6237, 8092, 4561, 31947, -43006, 74630,
	-1, 19, -41, 190, 227, 244, -711, 2085, 1822, 3705, -6589, 8492, 3776, 30112, -44821, 74313,
	-1, 17, -45, 183, 228, 197, -779, 2075, 1739, 3351, -6935, 8840, 2935, 28289, -46617, 73908,
	-1, 16, -49, 176, 228, 153, -848, 2057, 1644, 3004, -7271, 9139, 2037, 26482, -48390, 73415,
	-2, 14, -53, 169, 227, 111, -919, 2032, 1535, 2663, -7597, 9389, 1082, 24694, -50137, 72835,
	-2, 13, -58, 161, 224, 72, -991, 2001, 1414, 2330, -7910, 9592, 70, 22929, -51853, 72169,
	-2, 11, -63, 154, 221, 36, -1064, 1962, 1280, 2006, -8209, 9750, -998, 21189, -53534, 71420,
	-2, 10, -68, 147, 215, 2, -1137, 1919, 1131, 1692, -8491, 9863, -2122, 19478, -55178, 70590,
	-3, 9, -73, 139, 208, -29, -1210, 1870, 970, 1388, -8755, 9935, -3300, 17799, -56778, 69679,
	-3, 8, -79, 132, 200, -57, -1283, 1817, 794, 1095, -8998, 9966, -4533, 16155, -58333, 68692,
	-4, 7, -85, 125, 189, -83, -1356, 1759, 605, 814, -9219, 9959, -5818, 14548, -59838, 67629,
	-4, 7, -91, 117, 177, -106, -1428, 1698, 402, 545, -9416, 9916, -7154, 12980, -61289, 66494,
	-5, 6, -97, 111, 163, -127, -1498, 1634, 185, 288, -9585, 9838, -8540, 11455, -62684, 65290,
}

// mp3dScalePcm mirrors upstream mp3d_scale_pcm's MINIMP3_FLOAT_OUTPUT path
// (tools/oracle/minimp3.h:1445-1448): scale by 1/32768. The oracle builds
// with -DMINIMP3_FLOAT_OUTPUT, so this is the reference. 1.0/32768.0 is
// exactly 2^-15 in float32, so the untyped constant converts without loss
// and the multiply is a single exact scaling with no double promotion.
func mp3dScalePcm(sample float32) float32 {
	return sample * (1.0 / 32768.0)
}

// mp3dDctIIGo mirrors upstream mp3d_DCT_II's scalar (non-SIMD) path
// (tools/oracle/minimp3.h:1368-1425): an in-place DCT-II over n columns of
// grbuf, each column strided 18 floats apart. The pin's flat t[4][8] scratch
// (indexed x[0]/x[8]/x[16]/x[24] as t[0..3][i]) is a plain [4][8] here. This
// is the reference the SSE2 and NEON kernels (dct_kernel_*) are checked
// against bit for bit, and the path the noasm build and architectures without
// a kernel run.
//
// Float discipline: several products feed a later + or - (t2/t3 into
// mat[2]/mat[3], the x6/x3 rotations into x0/xt and mat[2]/mat[6], and the
// three "rotate by PI/8" products into x5/x7), any of which arm64 can fuse
// into an FMA. A bare local assignment does NOT block that fusion; the Go
// compiler fuses across statements. Each such product carries an explicit
// float32() conversion, the only reliable barrier, forcing a separate
// rounding step to match the pin under -ffp-contract=off. Combines of
// already-materialized add/sub results (t[2][i]+t[3][i] etc.) and a single
// (sum)*coeff product with no trailing add cannot fuse and are left bare.
//
//nolint:gocognit,gocyclo // faithful port of mp3d_DCT_II's three fixed loops; restructuring would break the bit-exact operation order.
func mp3dDctIIGo(grbuf []float32, n int) {
	for k := range n {
		var mat [4][8]float32
		y := grbuf[k:]

		for i := range 8 {
			y0 := y[i*18]
			y1 := y[(15-i)*18]
			y2 := y[(16+i)*18]
			y3 := y[(31-i)*18]
			t0 := y0 + y3
			t1 := y1 + y2
			t2 := float32((y1 - y2) * gSec[3*i+0])
			t3 := float32((y0 - y3) * gSec[3*i+1])
			mat[0][i] = t0 + t1
			mat[1][i] = (t0 - t1) * gSec[3*i+2]
			mat[2][i] = t3 + t2
			mat[3][i] = (t3 - t2) * gSec[3*i+2]
		}

		for r := range 4 {
			x0, x1, x2, x3 := mat[r][0], mat[r][1], mat[r][2], mat[r][3]
			x4, x5, x6, x7 := mat[r][4], mat[r][5], mat[r][6], mat[r][7]
			var xt float32
			xt = x0 - x7
			x0 += x7
			x7 = x1 - x6
			x1 += x6
			x6 = x2 - x5
			x2 += x5
			x5 = x3 - x4
			x3 += x4
			x4 = x0 - x3
			x0 += x3
			x3 = x1 - x2
			x1 += x2
			mat[r][0] = x0 + x1
			mat[r][4] = (x0 - x1) * 0.70710677
			x5 += x6
			x6 = float32((x6 + x7) * 0.70710677)
			x7 += xt
			x3 = float32((x3 + x4) * 0.70710677)
			// rotate by PI/8: the explicit float32() on each product is the
			// barrier that blocks arm64 FMA fusion against the following +=/-=
			// (a bare local assignment does not; the Go compiler fuses across
			// statements).
			p := float32(x7 * 0.198912367)
			x5 -= p
			p = float32(x5 * 0.382683432)
			x7 += p
			p = float32(x7 * 0.198912367)
			x5 -= p
			x0 = xt - x6
			xt += x6
			mat[r][1] = (xt + x7) * 0.50979561
			mat[r][2] = (x4 + x3) * 0.54119611
			mat[r][3] = (x0 - x5) * 0.60134488
			mat[r][5] = (x0 + x5) * 0.89997619
			mat[r][6] = (x4 - x3) * 1.30656302
			mat[r][7] = (xt - x7) * 2.56291556
		}

		for i := range 7 {
			y[0*18] = mat[0][i]
			y[1*18] = mat[2][i] + mat[3][i] + mat[3][i+1]
			y[2*18] = mat[1][i] + mat[1][i+1]
			y[3*18] = mat[2][i+1] + mat[3][i] + mat[3][i+1]
			y = y[4*18:]
		}
		y[0*18] = mat[0][7]
		y[1*18] = mat[2][7] + mat[3][7]
		y[2*18] = mat[1][7]
		y[3*18] = mat[3][7]
	}
}

// mp3dSynthPair mirrors upstream mp3d_synth_pair (tools/oracle/minimp3.h:1451-1474):
// two windowed sums over the z[] filterbank memory (strided 64 floats apart),
// scaled to PCM. pcm writes at pcm[0] and pcm[16*nch]. The integer window
// weights are all exactly representable in float32, so multiplying a float32
// by them stays in float32 with no double promotion.
//
// Float discipline: each `a += (...)*w` is a c + a*b site, and arm64 can
// fuse the product into an FMA against the accumulator. A bare local
// assignment does NOT block that (the Go compiler fuses across statements),
// so every product carries an explicit float32() conversion, the only
// reliable barrier. The two initial `a = (...)*w` products are wrapped for
// the same reason: each is used only by the next `a += t`, so without the
// wrap arm64 fuses that first multiply into the accumulate instead.
func mp3dSynthPair(pcm []float32, nch int, z []float32) {
	var a, t float32

	a = float32((z[14*64] - z[0*64]) * 29)
	t = float32((z[1*64] + z[13*64]) * 213)
	a += t
	t = float32((z[12*64] - z[2*64]) * 459)
	a += t
	t = float32((z[3*64] + z[11*64]) * 2037)
	a += t
	t = float32((z[10*64] - z[4*64]) * 5153)
	a += t
	t = float32((z[5*64] + z[9*64]) * 6574)
	a += t
	t = float32((z[8*64] - z[6*64]) * 37489)
	a += t
	t = float32(z[7*64] * 75038)
	a += t
	pcm[0] = mp3dScalePcm(a)

	z = z[2:]
	a = float32(z[14*64] * 104)
	t = float32(z[12*64] * 1567)
	a += t
	t = float32(z[10*64] * 9727)
	a += t
	t = float32(z[8*64] * 64019)
	a += t
	t = float32(z[6*64] * -9975)
	a += t
	t = float32(z[4*64] * -45)
	a += t
	t = float32(z[2*64] * 146)
	a += t
	t = float32(z[0*64] * -5)
	a += t
	pcm[16*nch] = mp3dScalePcm(a)
}

// synthZOff mirrors the `zlin = lins + 15*64` offset in mp3d_synth
// (tools/oracle/minimp3.h:1499): the pin indexes zlin with negative offsets
// (e.g. zlin[4*i - 15*64]) that always resolve to a non-negative lins index,
// so this port indexes lins with the absolute offset instead of slicing zlin
// (a negative Go slice index would panic).
const synthZOff = 15 * 64

// synS0, synS1 and synS2 are one lane of mp3d_synth's S0/S1/S2 macros
// (tools/oracle/minimp3.h:1601-1603): S0 assigns b = vz*w1 + vy*w0 and
// a = vz*w0 - vy*w1, S1 accumulates the same sums, S2 accumulates with
// a += vy*w1 - vz*w0. S2 keeps that operand order rather than negating the
// S1 difference: the two differ in the sign of a zero result.
//
// Float discipline: every product carries an explicit float32() conversion,
// the only reliable barrier against arm64 fusing it into an FMA against the
// following combine (a bare local assignment does not; the Go compiler fuses
// across statements). Both products round, then their sum or difference
// rounds, then the accumulate rounds, as the pin evaluates under
// -ffp-contract=off. Each helper is small enough to inline.
func synS0(vz, vy, w0, w1 float32) (a, b float32) {
	return float32(vz*w0) - float32(vy*w1), float32(vz*w1) + float32(vy*w0)
}

func synS1(a, b, vz, vy, w0, w1 float32) (na, nb float32) {
	return a + (float32(vz*w0) - float32(vy*w1)), b + (float32(vz*w1) + float32(vy*w0))
}

func synS2(a, b, vz, vy, w0, w1 float32) (na, nb float32) {
	return a + (float32(vy*w1) - float32(vz*w0)), b + (float32(vz*w1) + float32(vy*w0))
}

// synLinsLen is the span of lins one mp3dSynth call touches: its highest
// index is the zlin[4*31+3] store, synthZOff+4*31+3 = 1087.
const synLinsLen = synthZOff + 4*31 + 4

// synRowLen is the span of lins one iteration i reads, starting at 4*i:
// window rows k = 15 down to 0 at 64*(15-k), offsets 0..963.
const synRowLen = synthZOff + 4

// mp3dSynth mirrors upstream mp3d_synth's scalar (non-SIMD, float-output)
// path (tools/oracle/minimp3.h:1476-1516, 1598-1625): the polyphase
// synthesis of one pair of subbands into 64 interleaved PCM samples per
// channel, updating the zlin filterbank memory in place. xl points at the
// current subband within a channel's DCT-II output; the second channel's
// matching subband is 576 floats on. dstl is the PCM write cursor; lins is
// the shared filterbank memory (whose tail becomes the next call's history).
//
// Reordering, all bit-neutral: the pin interleaves each iteration's eight
// zlin stores with its window steps, and runs the four mp3d_synth_pair calls
// before the loop. No iteration reads a slot another iteration stores, no
// store overwrites a slot an earlier iteration or a pair call read, so the
// stores all run first, then the pair calls, then the window loop
// (synthLoopStereo, synthLoopMono). In mono the pin aliases xr to xl and
// dstr to dstl, so lanes 1 and 3 are computed and then overwritten by lanes
// 0 and 2; every lane's arithmetic is independent, so the mono path drops
// them and leaves their lins slots unwritten (mp3dSynthGranule saves only
// the even entries in mono).
func mp3dSynth(xl, dstl []float32, nch int, lins []float32) {
	z := (*[synLinsLen]float32)(lins[:synLinsLen])
	l := (*[560]float32)(xl[:560])
	if nch == 1 {
		z[synthZOff+4*15] = l[18*16]
		z[synthZOff+4*15+2] = l[0]
		z[synthZOff+4*31] = l[1+18*16]
		z[synthZOff+4*31+2] = l[1]
		for i := range 15 {
			z[synthZOff+4*i] = l[18*(31-i)]
			z[synthZOff+4*i+2] = l[1+18*(31-i)]
			z[synthZOff+4*i+64] = l[1+18*(1+i)]
			z[synthZOff+4*i-64+2] = l[18*(1+i)]
		}
		dst := (*[64]float32)(dstl[:64])
		mp3dSynthPair(dst[:], 1, z[4*15:])
		mp3dSynthPair(dst[32:], 1, z[4*15+64:])
		synthLoopMono(z, dst)
		return
	}
	r := (*[560]float32)(xl[576 : 576+560])
	z[synthZOff+4*15] = l[18*16]
	z[synthZOff+4*15+1] = r[18*16]
	z[synthZOff+4*15+2] = l[0]
	z[synthZOff+4*15+3] = r[0]
	z[synthZOff+4*31] = l[1+18*16]
	z[synthZOff+4*31+1] = r[1+18*16]
	z[synthZOff+4*31+2] = l[1]
	z[synthZOff+4*31+3] = r[1]
	for i := range 15 {
		z[synthZOff+4*i] = l[18*(31-i)]
		z[synthZOff+4*i+1] = r[18*(31-i)]
		z[synthZOff+4*i+2] = l[1+18*(31-i)]
		z[synthZOff+4*i+3] = r[1+18*(31-i)]
		z[synthZOff+4*i+64] = l[1+18*(1+i)]
		z[synthZOff+4*i+64+1] = r[1+18*(1+i)]
		z[synthZOff+4*i-64+2] = l[18*(1+i)]
		z[synthZOff+4*i-64+3] = r[18*(1+i)]
	}
	dst := (*[128]float32)(dstl[:128])
	mp3dSynthPair(dst[1:], 2, z[4*15+1:])
	mp3dSynthPair(dst[1+64:], 2, z[4*15+64+1:])
	mp3dSynthPair(dst[:], 2, z[4*15:])
	mp3dSynthPair(dst[64:], 2, z[4*15+64:])
	synthLoopStereo(z, dst)
}

// synthLoopStereoGo is the pure-Go window loop of mp3dSynth for two channels,
// and the reference the SSE2 and NEON kernels (synth_kernel_*) are checked
// against bit for bit. For each iteration i it runs S0(0) S2(1) S1(2) S2(3)
// S1(4) S2(5) S1(6) S2(7) on the four lanes and stores the eight scaled sums.
// Step k reads vz = zlin[4*i - 64*k] (z[64*(15-k)] below) and
// vy = zlin[4*i - 64*(15-k)] (z[64*k]). The iterations are independent, so
// this form runs them in ascending i (the kernels run i from 14 down, as the
// pin does); the window row of iteration i is gWin[16*(14-i):], where the
// pin's single advancing cursor stands when its loop runs i from 14 down.
func synthLoopStereoGo(lins *[synLinsLen]float32, dst *[128]float32) {
	for i := range 15 {
		z := (*[synRowLen]float32)(lins[4*i : 4*i+synRowLen])
		w := (*[16]float32)(gWin[16*(14-i):])

		a0, b0 := synS0(z[960], z[0], w[0], w[1])
		a1, b1 := synS0(z[961], z[1], w[0], w[1])
		a2, b2 := synS0(z[962], z[2], w[0], w[1])
		a3, b3 := synS0(z[963], z[3], w[0], w[1])

		a0, b0 = synS2(a0, b0, z[896], z[64], w[2], w[3])
		a1, b1 = synS2(a1, b1, z[897], z[65], w[2], w[3])
		a2, b2 = synS2(a2, b2, z[898], z[66], w[2], w[3])
		a3, b3 = synS2(a3, b3, z[899], z[67], w[2], w[3])

		a0, b0 = synS1(a0, b0, z[832], z[128], w[4], w[5])
		a1, b1 = synS1(a1, b1, z[833], z[129], w[4], w[5])
		a2, b2 = synS1(a2, b2, z[834], z[130], w[4], w[5])
		a3, b3 = synS1(a3, b3, z[835], z[131], w[4], w[5])

		a0, b0 = synS2(a0, b0, z[768], z[192], w[6], w[7])
		a1, b1 = synS2(a1, b1, z[769], z[193], w[6], w[7])
		a2, b2 = synS2(a2, b2, z[770], z[194], w[6], w[7])
		a3, b3 = synS2(a3, b3, z[771], z[195], w[6], w[7])

		a0, b0 = synS1(a0, b0, z[704], z[256], w[8], w[9])
		a1, b1 = synS1(a1, b1, z[705], z[257], w[8], w[9])
		a2, b2 = synS1(a2, b2, z[706], z[258], w[8], w[9])
		a3, b3 = synS1(a3, b3, z[707], z[259], w[8], w[9])

		a0, b0 = synS2(a0, b0, z[640], z[320], w[10], w[11])
		a1, b1 = synS2(a1, b1, z[641], z[321], w[10], w[11])
		a2, b2 = synS2(a2, b2, z[642], z[322], w[10], w[11])
		a3, b3 = synS2(a3, b3, z[643], z[323], w[10], w[11])

		a0, b0 = synS1(a0, b0, z[576], z[384], w[12], w[13])
		a1, b1 = synS1(a1, b1, z[577], z[385], w[12], w[13])
		a2, b2 = synS1(a2, b2, z[578], z[386], w[12], w[13])
		a3, b3 = synS1(a3, b3, z[579], z[387], w[12], w[13])

		a0, b0 = synS2(a0, b0, z[512], z[448], w[14], w[15])
		a1, b1 = synS2(a1, b1, z[513], z[449], w[14], w[15])
		a2, b2 = synS2(a2, b2, z[514], z[450], w[14], w[15])
		a3, b3 = synS2(a3, b3, z[515], z[451], w[14], w[15])

		dst[(15-i)*2] = mp3dScalePcm(a0)
		dst[(15-i)*2+1] = mp3dScalePcm(a1)
		dst[(17+i)*2] = mp3dScalePcm(b0)
		dst[(17+i)*2+1] = mp3dScalePcm(b1)
		dst[(47-i)*2] = mp3dScalePcm(a2)
		dst[(47-i)*2+1] = mp3dScalePcm(a3)
		dst[(49+i)*2] = mp3dScalePcm(b2)
		dst[(49+i)*2+1] = mp3dScalePcm(b3)
	}
}

// synthLoopMonoGo is synthLoopStereoGo for one channel: lanes 0 and 2 only.
func synthLoopMonoGo(lins *[synLinsLen]float32, dst *[64]float32) {
	for i := range 15 {
		z := (*[synRowLen]float32)(lins[4*i : 4*i+synRowLen])
		w := (*[16]float32)(gWin[16*(14-i):])

		a0, b0 := synS0(z[960], z[0], w[0], w[1])
		a2, b2 := synS0(z[962], z[2], w[0], w[1])
		a0, b0 = synS2(a0, b0, z[896], z[64], w[2], w[3])
		a2, b2 = synS2(a2, b2, z[898], z[66], w[2], w[3])
		a0, b0 = synS1(a0, b0, z[832], z[128], w[4], w[5])
		a2, b2 = synS1(a2, b2, z[834], z[130], w[4], w[5])
		a0, b0 = synS2(a0, b0, z[768], z[192], w[6], w[7])
		a2, b2 = synS2(a2, b2, z[770], z[194], w[6], w[7])
		a0, b0 = synS1(a0, b0, z[704], z[256], w[8], w[9])
		a2, b2 = synS1(a2, b2, z[706], z[258], w[8], w[9])
		a0, b0 = synS2(a0, b0, z[640], z[320], w[10], w[11])
		a2, b2 = synS2(a2, b2, z[642], z[322], w[10], w[11])
		a0, b0 = synS1(a0, b0, z[576], z[384], w[12], w[13])
		a2, b2 = synS1(a2, b2, z[578], z[386], w[12], w[13])
		a0, b0 = synS2(a0, b0, z[512], z[448], w[14], w[15])
		a2, b2 = synS2(a2, b2, z[514], z[450], w[14], w[15])

		dst[15-i] = mp3dScalePcm(a0)
		dst[17+i] = mp3dScalePcm(b0)
		dst[47-i] = mp3dScalePcm(a2)
		dst[49+i] = mp3dScalePcm(b2)
	}
}

// mp3dSynthGranule mirrors upstream mp3d_synth_granule
// (tools/oracle/minimp3.h:1629-1655): runs the DCT-II over each channel's
// nbands columns, seeds the filterbank memory from qmfState, synthesizes each
// even subband pair into pcm, then saves the tail back into qmfState. grbuf
// is the flat 2*576 spectral buffer (channel c at grbuf[576*c:]); lins is the
// scratch syn buffer. MINIMP3_NONSTANDARD_BUT_LOGICAL is not defined in the
// oracle build, so the mono write-back uses the strided (every-other-float)
// form.
func mp3dSynthGranule(qmfState, grbuf []float32, nbands, nch int, pcm, lins []float32) {
	for i := range nch {
		mp3dDctII(grbuf[576*i:576*i+576], nbands)
	}

	copy(lins[:15*64], qmfState[:15*64])

	for i := 0; i < nbands; i += 2 {
		mp3dSynth(grbuf[i:], pcm[32*nch*i:], nch, lins[i*64:])
	}

	if nch == 1 {
		for i := 0; i < 15*64; i += 2 {
			qmfState[i] = lins[nbands*64+i]
		}
	} else {
		copy(qmfState[:15*64], lins[nbands*64:nbands*64+15*64])
	}
}
