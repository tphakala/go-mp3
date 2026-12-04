//go:build !noasm

#include "textflag.h"

// mp3d_DCT_II's scalar path (tools/oracle/minimp3.h:1367-1426) on four (or
// two) adjacent columns at once: lane j is column k+j. The store stage keeps
// the scalar association (t[2][i] + t[3][i]) + t[3][i+1] (minimp3.h:1417,
// 1419), not the SIMD branch's t[2][i] + (t[3][i] + t[3][i+1])
// (minimp3.h:1337-1340), which rounds differently. Only FMUL, FADD and FSUB
// are used, never a fused multiply-add.
//
// R0 = &y[k], R1 = t (scratch [4][8] vectors, t[r][i] at (8r+i)*16 bytes),
// R2 = gSec cursor, R3..R6 = the four row cursors of stage 1 (rows i, 15-i,
// 16+i, 31-i; later the store cursor), R7 = loop count, R9 = 72 (one row of
// 18 floats in bytes), R10 = -72. The two-column form loads and stores 64
// bits; its upper two lanes are never stored.

DATA dctc<>+0(SB)/4, $0.70710677
DATA dctc<>+4(SB)/4, $0.198912367
DATA dctc<>+8(SB)/4, $0.382683432
DATA dctc<>+12(SB)/4, $0.50979561
DATA dctc<>+16(SB)/4, $0.54119611
DATA dctc<>+20(SB)/4, $0.60134488
DATA dctc<>+24(SB)/4, $0.89997619
DATA dctc<>+28(SB)/4, $1.30656302
DATA dctc<>+32(SB)/4, $2.56291556
GLOBL dctc<>(SB), RODATA|NOPTR, $36

// Stage 1 arithmetic for one i: y0..y3 in V0..V3, g_sec[3i..3i+2] in
// V20..V22; t[0..3][i] stored through R1, which then advances one vector.
#define STAGE1 \
	VLD1R.P 4(R2), [V20.S4]; \
	VLD1R.P 4(R2), [V21.S4]; \
	VLD1R.P 4(R2), [V22.S4]; \
	VFADD V3.S4, V0.S4, V4.S4; \
	VFADD V2.S4, V1.S4, V5.S4; \
	VFSUB V2.S4, V1.S4, V6.S4; \
	VFMUL V20.S4, V6.S4, V6.S4; \
	VFSUB V3.S4, V0.S4, V7.S4; \
	VFMUL V21.S4, V7.S4, V7.S4; \
	VFADD V5.S4, V4.S4, V8.S4; \
	VFSUB V5.S4, V4.S4, V9.S4; \
	VFMUL V22.S4, V9.S4, V9.S4; \
	VFADD V6.S4, V7.S4, V10.S4; \
	VFSUB V6.S4, V7.S4, V11.S4; \
	VFMUL V22.S4, V11.S4, V11.S4; \
	FMOVQ F8, (R1); \
	FMOVQ F9, 128(R1); \
	FMOVQ F10, 256(R1); \
	FMOVQ F11, 384(R1); \
	ADD $16, R1

// Stage 2 for row r at byte offset OFF of t: the 8-point butterfly, in place.
// Constants: V23 = 0.70710677, V24 = 0.198912367, V25 = 0.382683432,
// V26..V31 = the six output scales.
#define STAGE2(OFF) \
	FMOVQ (OFF+0)(R1), F0; \
	FMOVQ (OFF+16)(R1), F1; \
	FMOVQ (OFF+32)(R1), F2; \
	FMOVQ (OFF+48)(R1), F3; \
	FMOVQ (OFF+64)(R1), F4; \
	FMOVQ (OFF+80)(R1), F5; \
	FMOVQ (OFF+96)(R1), F6; \
	FMOVQ (OFF+112)(R1), F7; \
	VFSUB V7.S4, V0.S4, V8.S4; \
	VFADD V7.S4, V0.S4, V0.S4; \
	VFSUB V6.S4, V1.S4, V7.S4; \
	VFADD V6.S4, V1.S4, V1.S4; \
	VFSUB V5.S4, V2.S4, V6.S4; \
	VFADD V5.S4, V2.S4, V2.S4; \
	VFSUB V4.S4, V3.S4, V5.S4; \
	VFADD V4.S4, V3.S4, V3.S4; \
	VFSUB V3.S4, V0.S4, V4.S4; \
	VFADD V3.S4, V0.S4, V0.S4; \
	VFSUB V2.S4, V1.S4, V3.S4; \
	VFADD V2.S4, V1.S4, V1.S4; \
	VFADD V1.S4, V0.S4, V9.S4; \
	FMOVQ F9, (OFF+0)(R1); \
	VFSUB V1.S4, V0.S4, V9.S4; \
	VFMUL V23.S4, V9.S4, V9.S4; \
	FMOVQ F9, (OFF+64)(R1); \
	VFADD V6.S4, V5.S4, V5.S4; \
	VFADD V7.S4, V6.S4, V6.S4; \
	VFMUL V23.S4, V6.S4, V6.S4; \
	VFADD V8.S4, V7.S4, V7.S4; \
	VFADD V4.S4, V3.S4, V3.S4; \
	VFMUL V23.S4, V3.S4, V3.S4; \
	VFMUL V24.S4, V7.S4, V9.S4; \
	VFSUB V9.S4, V5.S4, V5.S4; \
	VFMUL V25.S4, V5.S4, V9.S4; \
	VFADD V9.S4, V7.S4, V7.S4; \
	VFMUL V24.S4, V7.S4, V9.S4; \
	VFSUB V9.S4, V5.S4, V5.S4; \
	VFSUB V6.S4, V8.S4, V0.S4; \
	VFADD V6.S4, V8.S4, V8.S4; \
	VFADD V7.S4, V8.S4, V9.S4; \
	VFMUL V26.S4, V9.S4, V9.S4; \
	FMOVQ F9, (OFF+16)(R1); \
	VFADD V3.S4, V4.S4, V9.S4; \
	VFMUL V27.S4, V9.S4, V9.S4; \
	FMOVQ F9, (OFF+32)(R1); \
	VFSUB V5.S4, V0.S4, V9.S4; \
	VFMUL V28.S4, V9.S4, V9.S4; \
	FMOVQ F9, (OFF+48)(R1); \
	VFADD V5.S4, V0.S4, V9.S4; \
	VFMUL V29.S4, V9.S4, V9.S4; \
	FMOVQ F9, (OFF+80)(R1); \
	VFSUB V3.S4, V4.S4, V9.S4; \
	VFMUL V30.S4, V9.S4, V9.S4; \
	FMOVQ F9, (OFF+96)(R1); \
	VFSUB V7.S4, V8.S4, V9.S4; \
	VFMUL V31.S4, V9.S4, V9.S4; \
	FMOVQ F9, (OFF+112)(R1)

// Stage 3 values for one i < 7, from t at R1 (t[r][i] at r*128): V12 =
// t0[i], V13 = (t2[i] + t3[i]) + t3[i+1], V14 = t1[i] + t1[i+1],
// V15 = (t2[i+1] + t3[i]) + t3[i+1]; R1 advances one vector.
#define STAGE3 \
	FMOVQ (R1), F12; \
	FMOVQ 128(R1), F16; \
	FMOVQ 144(R1), F17; \
	FMOVQ 256(R1), F18; \
	FMOVQ 272(R1), F19; \
	FMOVQ 384(R1), F20; \
	FMOVQ 400(R1), F21; \
	VFADD V20.S4, V18.S4, V13.S4; \
	VFADD V21.S4, V13.S4, V13.S4; \
	VFADD V17.S4, V16.S4, V14.S4; \
	VFADD V20.S4, V19.S4, V15.S4; \
	VFADD V21.S4, V15.S4, V15.S4; \
	ADD $16, R1

#define SETUP \
	MOVD y+0(FP), R0; \
	MOVD t+8(FP), R1; \
	MOVD $·gSec(SB), R2; \
	MOVD $72, R9; \
	MOVD $-72, R10; \
	MOVD $dctc<>(SB), R11; \
	VLD1R.P 4(R11), [V23.S4]; \
	VLD1R.P 4(R11), [V24.S4]; \
	VLD1R.P 4(R11), [V25.S4]; \
	VLD1R.P 4(R11), [V26.S4]; \
	VLD1R.P 4(R11), [V27.S4]; \
	VLD1R.P 4(R11), [V28.S4]; \
	VLD1R.P 4(R11), [V29.S4]; \
	VLD1R.P 4(R11), [V30.S4]; \
	VLD1R (R11), [V31.S4]; \
	MOVD R0, R3; \
	ADD $1080, R0, R4; \
	ADD $1152, R0, R5; \
	ADD $2232, R0, R6; \
	MOVD $8, R7

#define STAGE2ALL \
	MOVD t+8(FP), R1; \
	STAGE2(0); \
	STAGE2(128); \
	STAGE2(256); \
	STAGE2(384); \
	MOVD R0, R3; \
	MOVD $7, R7

// func dctII4NEON(y *float32, t *[128]float32)
TEXT ·dctII4NEON(SB), NOSPLIT, $0-16
	SETUP
dctII4NEON_s1:
	VLD1.P (R3)(R9), [V0.S4]
	VLD1.P (R4)(R10), [V1.S4]
	VLD1.P (R5)(R9), [V2.S4]
	VLD1.P (R6)(R10), [V3.S4]
	STAGE1
	SUBS $1, R7
	BNE dctII4NEON_s1
	STAGE2ALL
dctII4NEON_s3:
	STAGE3
	VST1.P [V12.S4], (R3)(R9)
	VST1.P [V13.S4], (R3)(R9)
	VST1.P [V14.S4], (R3)(R9)
	VST1.P [V15.S4], (R3)(R9)
	SUBS $1, R7
	BNE dctII4NEON_s3
	// i = 7: t0[7], t2[7] + t3[7], t1[7], t3[7]
	FMOVQ (R1), F12
	FMOVQ 128(R1), F14
	FMOVQ 256(R1), F18
	FMOVQ 384(R1), F15
	VFADD V15.S4, V18.S4, V13.S4
	VST1.P [V12.S4], (R3)(R9)
	VST1.P [V13.S4], (R3)(R9)
	VST1.P [V14.S4], (R3)(R9)
	VST1 [V15.S4], (R3)
	RET

// func dctII2NEON(y *float32, t *[128]float32)
TEXT ·dctII2NEON(SB), NOSPLIT, $0-16
	SETUP
dctII2NEON_s1:
	VLD1.P (R3)(R9), [V0.S2]
	VLD1.P (R4)(R10), [V1.S2]
	VLD1.P (R5)(R9), [V2.S2]
	VLD1.P (R6)(R10), [V3.S2]
	STAGE1
	SUBS $1, R7
	BNE dctII2NEON_s1
	STAGE2ALL
dctII2NEON_s3:
	STAGE3
	VST1.P [V12.S2], (R3)(R9)
	VST1.P [V13.S2], (R3)(R9)
	VST1.P [V14.S2], (R3)(R9)
	VST1.P [V15.S2], (R3)(R9)
	SUBS $1, R7
	BNE dctII2NEON_s3
	// i = 7: t0[7], t2[7] + t3[7], t1[7], t3[7]
	FMOVQ (R1), F12
	FMOVQ 128(R1), F14
	FMOVQ 256(R1), F18
	FMOVQ 384(R1), F15
	VFADD V15.S4, V18.S4, V13.S4
	VST1.P [V12.S2], (R3)(R9)
	VST1.P [V13.S2], (R3)(R9)
	VST1.P [V14.S2], (R3)(R9)
	VST1 [V15.S2], (R3)
	RET
