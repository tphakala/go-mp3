//go:build !noasm

#include "textflag.h"

// func bandNoiseAVX2(xr *float64, ix *int32, n int, inv float64) float64
TEXT ·bandNoiseAVX2(SB), NOSPLIT, $0-40
	MOVQ xr+0(FP), SI
	MOVQ ix+8(FP), DX
	MOVQ n+16(FP), CX
	VBROADCASTSD inv+24(FP), Y15
	LEAQ ·pow43(SB), R8
	VPCMPEQD Y14, Y14, Y14
	VPSRLQ $1, Y14, Y14
	MOVL $8206, AX // maxQuant, the last index of pow43
	VMOVD AX, X13
	VPBROADCASTD X13, X13
	VXORPD Y0, Y0, Y0
	SUBQ $4, CX
	JLT  bntail
bnloop:
	VPABSD (DX), X1
	VANDPD (SI), Y14, Y3
	VPTEST X1, X1
	JZ   bnsquare // zero lines: the error is the line itself
	VPMINUD X13, X1, X1
	VMOVQ X1, AX
	VPEXTRQ $1, X1, BX
	MOVL AX, R9
	SHRQ $32, AX
	MOVL BX, R10
	SHRQ $32, BX
	VMOVSD (R8)(R9*8), X2
	VMOVHPD (R8)(AX*8), X2, X2
	VMOVSD (R8)(R10*8), X4
	VMOVHPD (R8)(BX*8), X4, X4
	VINSERTF128 $1, X4, Y2, Y2
	VMULPD Y15, Y2, Y2
	VSUBPD Y2, Y3, Y3
bnsquare:
	VMULPD Y3, Y3, Y3
	VADDPD Y3, Y0, Y0
	ADDQ $32, SI
	ADDQ $16, DX
	SUBQ $4, CX
	JGE  bnloop
bntail:
	ADDQ $4, CX
	JZ   bndone
	VMOVQ (DX), X1
	VPABSD X1, X1
	VPMINUD X13, X1, X1
	VMOVQ X1, AX
	MOVL AX, R9
	SHRQ $32, AX
	VMOVSD (R8)(R9*8), X2
	VMOVHPD (R8)(AX*8), X2, X2
	VMULPD X15, X2, X2
	VANDPD (SI), X14, X3
	VSUBPD X2, X3, X3
	VMULPD X3, X3, X3
	VADDPD Y3, Y0, Y0
bndone:
	VEXTRACTF128 $1, Y0, X1
	VADDPD X1, X0, X0
	VUNPCKHPD X0, X0, X1
	VADDSD X1, X0, X0
	VMOVSD X0, ret+32(FP)
	VZEROUPPER
	RET
