//go:build !noasm

#include "textflag.h"

// The SSE2 form of the DCT-II kernel (see dct_kernel_arm64.s): the scalar
// path of mp3d_DCT_II (tools/oracle/minimp3.h:1367-1426) on four (or two)
// adjacent columns, store stage in the scalar association, MULPS, ADDPS and
// SUBPS only (SSE2 has no fused multiply-add). Memory is only read through
// MOVUPS, MOVSD and MOVSS, never as an arithmetic operand, so no alignment is
// required of grbuf or the scratch. The two-column form loads and stores 64
// bits; its upper two lanes are never stored.
//
// DX = &y[k], DI = t cursor, SI = gSec cursor, R8..R11 = the four row
// cursors of stage 1 (later R8 is the store cursor), CX = loop count.

DATA dctcs<>+0(SB)/4, $0.70710677
DATA dctcs<>+4(SB)/4, $0.198912367
DATA dctcs<>+8(SB)/4, $0.382683432
DATA dctcs<>+12(SB)/4, $0.50979561
DATA dctcs<>+16(SB)/4, $0.54119611
DATA dctcs<>+20(SB)/4, $0.60134488
DATA dctcs<>+24(SB)/4, $0.89997619
DATA dctcs<>+28(SB)/4, $1.30656302
DATA dctcs<>+32(SB)/4, $2.56291556
GLOBL dctcs<>(SB), RODATA|NOPTR, $36

#define BCAST(OFF, X) \
	MOVSS dctcs<>+OFF(SB), X; \
	SHUFPS $0, X, X

#define STAGE1 \
	MOVSS (SI), X12; \
	SHUFPS $0, X12, X12; \
	MOVSS 4(SI), X13; \
	SHUFPS $0, X13, X13; \
	MOVSS 8(SI), X14; \
	SHUFPS $0, X14, X14; \
	ADDQ $12, SI; \
	MOVAPS X0, X4; \
	ADDPS X3, X4; \
	MOVAPS X1, X5; \
	ADDPS X2, X5; \
	SUBPS X2, X1; \
	MULPS X12, X1; \
	SUBPS X3, X0; \
	MULPS X13, X0; \
	MOVAPS X4, X6; \
	ADDPS X5, X6; \
	SUBPS X5, X4; \
	MULPS X14, X4; \
	MOVAPS X0, X7; \
	ADDPS X1, X7; \
	SUBPS X1, X0; \
	MULPS X14, X0; \
	MOVUPS X6, (DI); \
	MOVUPS X4, 128(DI); \
	MOVUPS X7, 256(DI); \
	MOVUPS X0, 384(DI); \
	ADDQ $16, DI

#define STAGE2(OFF) \
	MOVUPS (OFF+0)(DI), X0; \
	MOVUPS (OFF+16)(DI), X1; \
	MOVUPS (OFF+32)(DI), X2; \
	MOVUPS (OFF+48)(DI), X3; \
	MOVUPS (OFF+64)(DI), X4; \
	MOVUPS (OFF+80)(DI), X5; \
	MOVUPS (OFF+96)(DI), X6; \
	MOVUPS (OFF+112)(DI), X7; \
	MOVAPS X0, X8; \
	SUBPS X7, X8; \
	ADDPS X7, X0; \
	MOVAPS X1, X7; \
	SUBPS X6, X7; \
	ADDPS X6, X1; \
	MOVAPS X2, X6; \
	SUBPS X5, X6; \
	ADDPS X5, X2; \
	MOVAPS X3, X5; \
	SUBPS X4, X5; \
	ADDPS X4, X3; \
	MOVAPS X0, X4; \
	SUBPS X3, X4; \
	ADDPS X3, X0; \
	MOVAPS X1, X3; \
	SUBPS X2, X3; \
	ADDPS X2, X1; \
	MOVAPS X0, X9; \
	ADDPS X1, X9; \
	MOVUPS X9, (OFF+0)(DI); \
	SUBPS X1, X0; \
	MULPS X10, X0; \
	MOVUPS X0, (OFF+64)(DI); \
	ADDPS X6, X5; \
	ADDPS X7, X6; \
	MULPS X10, X6; \
	ADDPS X8, X7; \
	ADDPS X4, X3; \
	MULPS X10, X3; \
	MOVAPS X7, X9; \
	MULPS X11, X9; \
	SUBPS X9, X5; \
	MOVAPS X5, X9; \
	MULPS X14, X9; \
	ADDPS X9, X7; \
	MOVAPS X7, X9; \
	MULPS X11, X9; \
	SUBPS X9, X5; \
	MOVAPS X8, X0; \
	SUBPS X6, X0; \
	ADDPS X6, X8; \
	BCAST(12, X13); \
	MOVAPS X8, X9; \
	ADDPS X7, X9; \
	MULPS X13, X9; \
	MOVUPS X9, (OFF+16)(DI); \
	BCAST(16, X13); \
	MOVAPS X4, X9; \
	ADDPS X3, X9; \
	MULPS X13, X9; \
	MOVUPS X9, (OFF+32)(DI); \
	BCAST(20, X13); \
	MOVAPS X0, X9; \
	SUBPS X5, X9; \
	MULPS X13, X9; \
	MOVUPS X9, (OFF+48)(DI); \
	BCAST(24, X13); \
	ADDPS X5, X0; \
	MULPS X13, X0; \
	MOVUPS X0, (OFF+80)(DI); \
	BCAST(28, X13); \
	SUBPS X3, X4; \
	MULPS X13, X4; \
	MOVUPS X4, (OFF+96)(DI); \
	BCAST(32, X13); \
	SUBPS X7, X8; \
	MULPS X13, X8; \
	MOVUPS X8, (OFF+112)(DI)

// Stage 3 values for one i < 7: X0 = t0[i], X1 = (t2[i] + t3[i]) + t3[i+1],
// X2 = t1[i] + t1[i+1], X3 = (t2[i+1] + t3[i]) + t3[i+1].
#define STAGE3 \
	MOVUPS (DI), X0; \
	MOVUPS 128(DI), X2; \
	MOVUPS 144(DI), X4; \
	MOVUPS 256(DI), X1; \
	MOVUPS 272(DI), X3; \
	MOVUPS 384(DI), X5; \
	MOVUPS 400(DI), X6; \
	ADDPS X5, X1; \
	ADDPS X6, X1; \
	ADDPS X4, X2; \
	ADDPS X5, X3; \
	ADDPS X6, X3; \
	ADDQ $16, DI

// func dctII4SSE(y *float32, t *[128]float32)
TEXT ·dctII4SSE(SB), NOSPLIT, $0-16
	MOVQ y+0(FP), DX
	MOVQ t+8(FP), DI
	LEAQ ·gSec(SB), SI
	MOVQ DX, R8
	LEAQ 1080(DX), R9
	LEAQ 1152(DX), R10
	LEAQ 2232(DX), R11
	MOVQ $8, CX
dctII4SSE_s1:
	MOVUPS (R8), X0
	MOVUPS (R9), X1
	MOVUPS (R10), X2
	MOVUPS (R11), X3
	ADDQ $72, R8
	SUBQ $72, R9
	ADDQ $72, R10
	SUBQ $72, R11
	STAGE1
	DECQ CX
	JNZ dctII4SSE_s1
	MOVQ t+8(FP), DI
	BCAST(0, X10)
	BCAST(4, X11)
	BCAST(8, X14)
	STAGE2(0)
	STAGE2(128)
	STAGE2(256)
	STAGE2(384)
	MOVQ DX, R8
	MOVQ $7, CX
dctII4SSE_s3:
	STAGE3
	MOVUPS X0, (R8)
	MOVUPS X1, 72(R8)
	MOVUPS X2, 144(R8)
	MOVUPS X3, 216(R8)
	ADDQ $288, R8
	DECQ CX
	JNZ dctII4SSE_s3
	// i = 7: t0[7], t2[7] + t3[7], t1[7], t3[7]
	MOVUPS (DI), X0
	MOVUPS 128(DI), X2
	MOVUPS 256(DI), X1
	MOVUPS 384(DI), X3
	ADDPS X3, X1
	MOVUPS X0, (R8)
	MOVUPS X1, 72(R8)
	MOVUPS X2, 144(R8)
	MOVUPS X3, 216(R8)
	RET

// func dctII2SSE(y *float32, t *[128]float32)
TEXT ·dctII2SSE(SB), NOSPLIT, $0-16
	MOVQ y+0(FP), DX
	MOVQ t+8(FP), DI
	LEAQ ·gSec(SB), SI
	MOVQ DX, R8
	LEAQ 1080(DX), R9
	LEAQ 1152(DX), R10
	LEAQ 2232(DX), R11
	MOVQ $8, CX
dctII2SSE_s1:
	MOVSD (R8), X0
	MOVSD (R9), X1
	MOVSD (R10), X2
	MOVSD (R11), X3
	ADDQ $72, R8
	SUBQ $72, R9
	ADDQ $72, R10
	SUBQ $72, R11
	STAGE1
	DECQ CX
	JNZ dctII2SSE_s1
	MOVQ t+8(FP), DI
	BCAST(0, X10)
	BCAST(4, X11)
	BCAST(8, X14)
	STAGE2(0)
	STAGE2(128)
	STAGE2(256)
	STAGE2(384)
	MOVQ DX, R8
	MOVQ $7, CX
dctII2SSE_s3:
	STAGE3
	MOVSD X0, (R8)
	MOVSD X1, 72(R8)
	MOVSD X2, 144(R8)
	MOVSD X3, 216(R8)
	ADDQ $288, R8
	DECQ CX
	JNZ dctII2SSE_s3
	// i = 7: t0[7], t2[7] + t3[7], t1[7], t3[7]
	MOVUPS (DI), X0
	MOVUPS 128(DI), X2
	MOVUPS 256(DI), X1
	MOVUPS 384(DI), X3
	ADDPS X3, X1
	MOVSD X0, (R8)
	MOVSD X1, 72(R8)
	MOVSD X2, 144(R8)
	MOVSD X3, 216(R8)
	RET
