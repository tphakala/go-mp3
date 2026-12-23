//go:build !noasm

#include "textflag.h"

// func prefixCostsAVX2(idx *[288]uint16, pb *[40]int, class *[40]uint8, nBands int, cost *[40][16]uint16, floor *[40]int32, rows *[256][16]uint16, adj *[29]rangeAdjust)
TEXT ·prefixCostsAVX2(SB), NOSPLIT, $0-64
	MOVQ idx+0(FP), SI
	MOVQ pb+8(FP), BX
	MOVQ class+16(FP), R12
	MOVQ nBands+24(FP), CX
	MOVQ cost+32(FP), DI
	MOVQ floor+40(FP), R11
	MOVQ rows+48(FP), R8
	MOVQ adj+56(FP), R9
	VPXOR Y0, Y0, Y0   // 16 running sums
	VPXOR Y1, Y1, Y1   // the previous band's
	XORL DX, DX
	XORL R13, R13
	TESTQ CX, CX
	JZ   done

band:
	ADDQ $8, BX
	MOVQ (BX), R10
	CMPQ DX, R10
	JGE  store

pair:
	MOVBLZX (SI)(DX*2), AX // the low byte, as prefixCostsGo takes it
	SHLL $5, AX
	VPADDW (R8)(AX*1), Y0, Y0
	INCQ DX
	CMPQ DX, R10
	JLT  pair

	MOVBLZX (R12), AX
	SHLL $6, AX
	VPSUBW Y1, Y0, Y2
	VPBROADCASTW X2, Y3
	VPMULLW 32(R9)(AX*1), Y3, Y3
	VPADDW Y3, Y2, Y2
	VPOR (R9)(AX*1), Y2, Y2
	VEXTRACTI128 $1, Y2, X3
	VPMINUW X3, X2, X2
	VPHMINPOSUW X2, X2
	VPEXTRW $0, X2, AX
	ADDL AX, R13
	VMOVDQA Y0, Y1

store:
	VMOVDQU Y0, 32(DI)
	MOVL R13, 4(R11)
	ADDQ $4, R11
	INCQ R12
	ADDQ $32, DI
	DECQ CX
	JNZ  band

done:
	VZEROUPPER
	RET

// func rangeMinAVX2(hi, lo *[16]uint16, adj *rangeAdjust) int
TEXT ·rangeMinAVX2(SB), NOSPLIT, $0-32
	MOVQ hi+0(FP), SI
	MOVQ lo+8(FP), DI
	MOVQ adj+16(FP), DX
	VMOVDQU (SI), Y0
	VPSUBW (DI), Y0, Y0
	VPBROADCASTW X0, Y1
	VPMULLW 32(DX), Y1, Y1
	VPADDW Y1, Y0, Y0
	VPOR (DX), Y0, Y0
	VEXTRACTI128 $1, Y0, X1
	VPMINUW X1, X0, X0
	VPHMINPOSUW X0, X0
	VPEXTRW $0, X0, AX
	MOVQ AX, ret+24(FP)
	VZEROUPPER
	RET
