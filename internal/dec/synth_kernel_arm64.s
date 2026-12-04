//go:build !noasm

#include "textflag.h"

// The window steps of mp3d_synth's scalar loop (tools/oracle/minimp3.h:1595-1626)
// on the four lanes of one iteration at once, one 128-bit register per
// accumulator. R0 = &lins[4*i], R1 = window cursor (advances 8 bytes per
// step, as the pin's `w`), V0 = a, V1 = b. Only FMUL, FADD and FSUB are used,
// never a fused multiply-add, so every product rounds before it is combined,
// as the oracle evaluates under -ffp-contract=off.
//
// Byte offsets into lins: step k reads vz at 4*(960-64k) and vy at 4*64k.
#define LOADW(ZO, YO) \
	VLD1R.P 4(R1), [V4.S4]; \
	VLD1R.P 4(R1), [V5.S4]; \
	FMOVQ ZO(R0), F2; \
	FMOVQ YO(R0), F3; \
	VFMUL V5.S4, V2.S4, V6.S4; \
	VFMUL V4.S4, V3.S4, V7.S4; \
	VFMUL V4.S4, V2.S4, V8.S4; \
	VFMUL V5.S4, V3.S4, V9.S4; \
	VFADD V7.S4, V6.S4, V6.S4

// S0: b = vz*w1 + vy*w0; a = vz*w0 - vy*w1
#define S0(ZO, YO) \
	LOADW(ZO, YO); \
	VMOV V6.B16, V1.B16; \
	VFSUB V9.S4, V8.S4, V0.S4

// S1: b += vz*w1 + vy*w0; a += vz*w0 - vy*w1
#define S1(ZO, YO) \
	LOADW(ZO, YO); \
	VFADD V6.S4, V1.S4, V1.S4; \
	VFSUB V9.S4, V8.S4, V8.S4; \
	VFADD V8.S4, V0.S4, V0.S4

// S2: b += vz*w1 + vy*w0; a += vy*w1 - vz*w0. This operand order, not a
// negated S1 difference: the two differ in the sign of a zero.
#define S2(ZO, YO) \
	LOADW(ZO, YO); \
	VFADD V6.S4, V1.S4, V1.S4; \
	VFSUB V8.S4, V9.S4, V9.S4; \
	VFADD V9.S4, V0.S4, V0.S4

// S0(0) S2(1) S1(2) S2(3) S1(4) S2(5) S1(6) S2(7), then the 2^-15 scale of
// mp3d_scale_pcm (V31).
#define WINDOW \
	S0(3840, 0); \
	S2(3584, 256); \
	S1(3328, 512); \
	S2(3072, 768); \
	S1(2816, 1024); \
	S2(2560, 1280); \
	S1(2304, 1536); \
	S2(2048, 1792); \
	VFMUL V31.S4, V0.S4, V0.S4; \
	VFMUL V31.S4, V1.S4, V1.S4

// func synthLoopStereoNEON(lins *[synLinsLen]float32, dst *[128]float32)
//
// Iterations run from i = 14 down, as the pin's loop does. R4..R7 hold the
// four store cursors: dst[(15-i)*2], dst[(17+i)*2], dst[(47-i)*2] and
// dst[(49+i)*2] at i = 14 (byte offsets 8, 248, 264, 504), each storing two
// lanes.
TEXT ·synthLoopStereoNEON(SB), NOSPLIT, $0-16
	MOVD lins+0(FP), R0
	MOVD dst+8(FP), R2
	ADD  $224, R0                  // &lins[4*14]
	MOVD $·gWin(SB), R1            // gWin[16*(14-i)] for i = 14
	MOVW $0x38000000, R3           // 2^-15
	VDUP R3, V31.S4
	ADD  $8, R2, R4
	ADD  $248, R2, R5
	ADD  $264, R2, R6
	ADD  $504, R2, R7
	MOVD $15, R3
stereo_loop:
	WINDOW
	VDUP V0.D[1], V10.D2
	VDUP V1.D[1], V11.D2
	FMOVD F0, (R4)                 // a0, a1
	FMOVD F1, (R5)                 // b0, b1
	FMOVD F10, (R6)                // a2, a3
	FMOVD F11, (R7)                // b2, b3
	ADD  $8, R4
	SUB  $8, R5
	ADD  $8, R6
	SUB  $8, R7
	SUB  $16, R0
	SUBS $1, R3
	BNE  stereo_loop
	RET

// func synthLoopMonoNEON(lins *[synLinsLen]float32, dst *[64]float32)
//
// All four lanes are computed (one register either way) but only lanes 0
// and 2 are stored: dst[15-i], dst[17+i], dst[47-i] and dst[49+i] at i = 14
// (byte offsets 4, 124, 132, 252).
TEXT ·synthLoopMonoNEON(SB), NOSPLIT, $0-16
	MOVD lins+0(FP), R0
	MOVD dst+8(FP), R2
	ADD  $224, R0
	MOVD $·gWin(SB), R1
	MOVW $0x38000000, R3
	VDUP R3, V31.S4
	ADD  $4, R2, R4
	ADD  $124, R2, R5
	ADD  $132, R2, R6
	ADD  $252, R2, R7
	MOVD $15, R3
mono_loop:
	WINDOW
	VDUP V0.S[2], V10.S4
	VDUP V1.S[2], V11.S4
	FMOVS F0, (R4)                 // a0
	FMOVS F1, (R5)                 // b0
	FMOVS F10, (R6)                // a2
	FMOVS F11, (R7)                // b2
	ADD  $4, R4
	SUB  $4, R5
	ADD  $4, R6
	SUB  $4, R7
	SUB  $16, R0
	SUBS $1, R3
	BNE  mono_loop
	RET
