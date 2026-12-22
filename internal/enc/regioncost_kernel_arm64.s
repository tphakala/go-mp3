//go:build !noasm

#include "textflag.h"

// func prefixCostsNEON(idx *[288]uint16, pb *[40]int, class *[40]uint8, nBands int, cost *[40][16]uint16, floor *[40]int32, rows *[256][16]uint16, adj *[29]rangeAdjust)
TEXT ·prefixCostsNEON(SB), NOSPLIT, $0-64
	MOVD idx+0(FP), R0
	MOVD pb+8(FP), R1
	MOVD class+16(FP), R2
	MOVD nBands+24(FP), R3
	MOVD cost+32(FP), R4
	MOVD floor+40(FP), R5
	MOVD rows+48(FP), R6
	MOVD adj+56(FP), R7
	VEOR V0.B16, V0.B16, V0.B16
	VEOR V1.B16, V1.B16, V1.B16
	VEOR V18.B16, V18.B16, V18.B16
	VEOR V19.B16, V19.B16, V19.B16
	MOVD $0, R8 // pair
	MOVD $0, R11 // floor so far
	ADD $32, R4
	ADD $4, R5
	CBZ R3, pdone
pband:
	ADD $8, R1
	MOVD (R1), R12
	CMP R12, R8
	BGE pstore
ppair:
	MOVBU.P 2(R0), R9 // the low byte, as prefixCostsGo takes it
	ADD R9<<5, R6, R9
	VLD1 (R9), [V2.H8, V3.H8]
	ADD $1, R8
	VADD V2.H8, V0.H8, V0.H8
	VADD V3.H8, V1.H8, V1.H8
	CMP R12, R8
	BLT ppair
	MOVBU (R2), R9
	ADD R9<<6, R7, R9
	VSUB V18.H8, V0.H8, V2.H8
	VSUB V19.H8, V1.H8, V3.H8
	VLD1 (R9), [V4.H8, V5.H8, V6.H8, V7.H8]
	VDUP V2.H[0], V16.H8
	VMLA V16.H8, V6.H8, V2.H8
	VMLA V16.H8, V7.H8, V3.H8
	VORR V4.B16, V2.B16, V2.B16
	VORR V5.B16, V3.B16, V3.B16
	VUMIN V2.H8, V3.H8, V2.H8
	VUMINV V2.H8, V2
	FMOVS F2, R10
	ADDW R10, R11, R11
	VORR V0.B16, V0.B16, V18.B16
	VORR V1.B16, V1.B16, V19.B16
pstore:
	VST1.P [V0.H8, V1.H8], 32(R4)
	MOVW.P R11, 4(R5)
	ADD $1, R2
	SUBS $1, R3
	BNE pband
pdone:
	RET

// func rangeMinNEON(hi, lo *[16]uint16, adj *rangeAdjust) int
TEXT ·rangeMinNEON(SB), NOSPLIT, $0-32
	MOVD hi+0(FP), R0
	MOVD lo+8(FP), R1
	MOVD adj+16(FP), R9
	VLD1 (R0), [V2.H8, V3.H8]
	VLD1 (R1), [V0.H8, V1.H8]
	VSUB V0.H8, V2.H8, V2.H8
	VSUB V1.H8, V3.H8, V3.H8
	VLD1 (R9), [V4.H8, V5.H8, V6.H8, V7.H8]
	VDUP V2.H[0], V16.H8
	VMLA V16.H8, V6.H8, V2.H8
	VMLA V16.H8, V7.H8, V3.H8
	VORR V4.B16, V2.B16, V2.B16
	VORR V5.B16, V3.B16, V3.B16
	VUMIN V2.H8, V3.H8, V2.H8
	VUMINV V2.H8, V2
	FMOVS F2, R10
	MOVD R10, ret+24(FP)
	RET
