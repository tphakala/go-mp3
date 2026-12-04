//go:build !noasm

#include "textflag.h"

// The SSE2 form of the window steps (see synth_kernel_arm64.s): SI =
// &lins[4*i], DI = window cursor (advances 8 bytes per step), X0 = a, X1 = b,
// X10 = 2^-15. Only MULPS, ADDPS and SUBPS are used; SSE2 has no fused
// multiply-add, so every product rounds before it is combined, as the oracle
// evaluates under -ffp-contract=off. Memory is only read through MOVSS and
// MOVUPS, never as an arithmetic operand, so no alignment is required of lins
// or gWin.
//
// Byte offsets into lins: step k reads vz at 4*(960-64k) and vy at 4*64k.
#define LOADW(ZO, YO) \
	MOVSS   (DI), X4; \
	SHUFPS  $0, X4, X4; \
	MOVSS   4(DI), X5; \
	SHUFPS  $0, X5, X5; \
	ADDQ    $8, DI; \
	MOVUPS  ZO(SI), X2; \
	MOVUPS  YO(SI), X3; \
	MOVAPS  X2, X6; \
	MULPS   X5, X6; \
	MOVAPS  X3, X7; \
	MULPS   X4, X7; \
	ADDPS   X7, X6; \
	MOVAPS  X2, X8; \
	MULPS   X4, X8; \
	MOVAPS  X3, X9; \
	MULPS   X5, X9

// S0: b = vz*w1 + vy*w0; a = vz*w0 - vy*w1
#define S0(ZO, YO) \
	LOADW(ZO, YO); \
	MOVAPS X6, X1; \
	MOVAPS X8, X0; \
	SUBPS  X9, X0

// S1: b += vz*w1 + vy*w0; a += vz*w0 - vy*w1
#define S1(ZO, YO) \
	LOADW(ZO, YO); \
	ADDPS X6, X1; \
	SUBPS X9, X8; \
	ADDPS X8, X0

// S2: b += vz*w1 + vy*w0; a += vy*w1 - vz*w0. This operand order, not a
// negated S1 difference: the two differ in the sign of a zero.
#define S2(ZO, YO) \
	LOADW(ZO, YO); \
	ADDPS X6, X1; \
	SUBPS X8, X9; \
	ADDPS X9, X0

// S0(0) S2(1) S1(2) S2(3) S1(4) S2(5) S1(6) S2(7), then the 2^-15 scale of
// mp3d_scale_pcm (X10).
#define WINDOW \
	S0(3840, 0); \
	S2(3584, 256); \
	S1(3328, 512); \
	S2(3072, 768); \
	S1(2816, 1024); \
	S2(2560, 1280); \
	S1(2304, 1536); \
	S2(2048, 1792); \
	MULPS X10, X0; \
	MULPS X10, X1

// func synthLoopStereoSSE(lins *[synLinsLen]float32, dst *[128]float32)
//
// Iterations run from i = 14 down, as the pin's loop does. R8..R11 hold the
// four store cursors: dst[(15-i)*2], dst[(17+i)*2], dst[(47-i)*2] and
// dst[(49+i)*2] at i = 14 (byte offsets 8, 248, 264, 504), each storing two
// lanes.
TEXT ·synthLoopStereoSSE(SB), NOSPLIT, $0-16
	MOVQ lins+0(FP), SI
	MOVQ dst+8(FP), DX
	ADDQ $224, SI                  // &lins[4*14]
	LEAQ ·gWin(SB), DI             // gWin[16*(14-i)] for i = 14
	MOVL $0x38000000, AX           // 2^-15
	MOVL AX, X10
	SHUFPS $0, X10, X10
	LEAQ 8(DX), R8
	LEAQ 248(DX), R9
	LEAQ 264(DX), R10
	LEAQ 504(DX), R11
	MOVQ $15, CX
stereo_loop:
	WINDOW
	MOVLPS X0, (R8)                // a0, a1
	MOVLPS X1, (R9)                // b0, b1
	MOVHPS X0, (R10)               // a2, a3
	MOVHPS X1, (R11)               // b2, b3
	ADDQ $8, R8
	SUBQ $8, R9
	ADDQ $8, R10
	SUBQ $8, R11
	SUBQ $16, SI
	DECQ CX
	JNZ  stereo_loop
	RET

// func synthLoopMonoSSE(lins *[synLinsLen]float32, dst *[64]float32)
//
// All four lanes are computed (one register either way) but only lanes 0
// and 2 are stored: dst[15-i], dst[17+i], dst[47-i] and dst[49+i] at i = 14
// (byte offsets 4, 124, 132, 252).
TEXT ·synthLoopMonoSSE(SB), NOSPLIT, $0-16
	MOVQ lins+0(FP), SI
	MOVQ dst+8(FP), DX
	ADDQ $224, SI
	LEAQ ·gWin(SB), DI
	MOVL $0x38000000, AX
	MOVL AX, X10
	SHUFPS $0, X10, X10
	LEAQ 4(DX), R8
	LEAQ 124(DX), R9
	LEAQ 132(DX), R10
	LEAQ 252(DX), R11
	MOVQ $15, CX
mono_loop:
	WINDOW
	MOVSS   X0, (R8)               // a0
	MOVSS   X1, (R9)               // b0
	MOVHLPS X0, X0
	MOVHLPS X1, X1
	MOVSS   X0, (R10)              // a2
	MOVSS   X1, (R11)              // b2
	ADDQ $4, R8
	SUBQ $4, R9
	ADDQ $4, R10
	SUBQ $4, R11
	SUBQ $16, SI
	DECQ CX
	JNZ  mono_loop
	RET
