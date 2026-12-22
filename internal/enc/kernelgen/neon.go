package main

import (
	"fmt"
	"strings"
)

// armv8 writes the NEON instructions of arm64.
type armv8 struct{}

var neon = &target{
	isa: armv8{}, name: "NEON", lanes: 4, regs: 32,
	pointers: []string{"R0", "R1", "R2", "R3", "R4", "R5", "R6", "R7"},
	constant: "%d(R12)",
	setPool:  "MOVD $analysisConstNEON<>(SB), R12",
	slot:     "16+%d(RSP)",
	mov:      "MOVD", add: "ADD", sub: "SUB",
	setCount: "MOVD $%d, R13", decCount: "SUBS $1, R13, R13", last: "CMP $1, R13",
	jumpEq: "BEQ", jumpNe: "BNE", jump: "B",
}

func (armv8) reg(r int) string { return fmt.Sprintf("V%d.S4", r) }

func (armv8) operand(string, bool) string { return "" }

func (v armv8) arith(o op, a int, src string, dst int) string {
	m := v.reg(a)
	if v.arithDistinct(o) {
		// FMIN and FMAX order the zeros and return NaN if either operand is
		// one, so the minimum is a where src > a, else src, and the maximum a
		// where a > src.
		less, more := src, m
		if o == opMin {
			less, more = m, src
		}
		return fmt.Sprintf("VFCMGT %s, %s, V%d.S4\nVBSL %s, V%d.B16, V%[3]d.B16", less, more, dst, strings.Replace(src, "S4", "B16", 1), a)
	}
	name := map[op]string{opAdd: "VFADD", opSub: "VFSUB", opMul: "VFMUL", opDiv: "VFDIV"}[o]
	return fmt.Sprintf("%s %s, %s, %s", name, src, m, v.reg(dst))
}

func (armv8) arithDistinct(o op) bool { return o == opMin || o == opMax }

func (v armv8) unary(o op, src, dst int) string {
	s, d := v.reg(src), v.reg(dst)
	switch o {
	case opSqrt:
		return fmt.Sprintf("VFSQRT %s, %s", s, d)
	case opExponent:
		return fmt.Sprintf("VUSHR $23, %s, %s\nVUCVTF %[2]s, %[2]s", s, d)
	case opFraction: // shift the bits above it out and come back
		return fmt.Sprintf("VSHL $9, %s, %s\nVUSHR $9, %[2]s, %[2]s\nVUCVTF %[2]s, %[2]s", s, d)
	case opReverse:
		return fmt.Sprintf("VREV64 %s, %s\nVEXT $8, V%[3]d.B16, V%[3]d.B16, V%[3]d.B16", s, d, dst)
	default:
		panic(fmt.Sprint("arm64: unary op ", o))
	}
}

func (armv8) load(addr string, dst int) string  { return fmt.Sprintf("FMOVQ %s, F%d", addr, dst) }
func (armv8) store(src int, addr string) string { return fmt.Sprintf("FMOVQ F%d, %s", src, addr) }
func (armv8) copy(src, dst int) string          { return fmt.Sprintf("VMOV V%d.B16, V%d.B16", src, dst) }

func (v armv8) loadRepeat4(addr string, dst int) string { return v.load(addr, dst) }

func (armv8) loadSame(addr string, dst int) string {
	return fmt.Sprintf("FMOVS %s, F%d\nVDUP V%[2]d.S[0], V%[2]d.S4", addr, dst)
}

func (armv8) zip(high, pairs bool, a, b, dst int) string {
	name, arrangement := "VZIP1", "S4"
	if high {
		name = "VZIP2"
	}
	if pairs {
		arrangement = "D2"
	}
	return fmt.Sprintf("%s V%d.%[5]s, V%[3]d.%[5]s, V%[4]d.%[5]s", name, b, a, dst, arrangement)
}

func (v armv8) loadRow(row func(int) string, i, dst int) string      { return v.load(row(i), dst) }
func (v armv8) storeRow(src int, row func(int) string, i int) string { return v.store(src, row(i)) }
