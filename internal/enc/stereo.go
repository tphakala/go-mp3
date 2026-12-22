package enc

// Stereo representation indexes for the four-way psymodel bank.
const (
	repL = 0
	repR = 1
	repM = 2
	repS = 3
)

// msPeMarginBits is the decision's static bias toward L/R (design
// decision 4; stateless, not hysteresis): M/S is
// chosen only when its summed PE undercuts L/R's by at least this many
// bits per frame.
const msPeMarginBits = 16.0

// butterflyXr fills the M and S spectra from the two channels' MDCT spectra:
// m[i] = (l[i]+r[i])*sqrtHalf, s[i] = (l[i]-r[i])*sqrtHalf.
func butterflyXr(xrL, xrR, xrM, xrS *[576]float64) {
	for i := range xrL {
		xrM[i] = (xrL[i] + xrR[i]) * sqrtHalf
		xrS[i] = (xrL[i] - xrR[i]) * sqrtHalf
	}
}

// msDecide reports whether the frame codes M/S: true when
// peM+peS + msPeMarginBits <= peL+peR, each summed over both granules.
func msDecide(peL, peR, peM, peS float64) bool {
	return peM+peS+msPeMarginBits <= peL+peR
}

// blockTypesAgree reports whether both channels decided the same block
// type for both granules (design decision 13's M/S veto seam, Inc7): a
// mismatched block type per granule makes M/S coding structurally
// undefined (there is no single window_switching side-info state for two
// coded channels wanting different windows), so codeFrame's DECIDE phase
// ANDs msDecide's PE-driven result with this before ever coding M/S.
func blockTypesAgree(bt *[2][2]int) bool {
	return bt[0][0] == bt[0][1] && bt[1][0] == bt[1][1]
}
