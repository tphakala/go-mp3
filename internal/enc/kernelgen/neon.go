package main

import "fmt"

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
	return fmt.Sprintf("%s %s, %s, %s", map[op]string{opAdd: "VFADD", opSub: "VFSUB", opMul: "VFMUL"}[o], src, v.reg(a), v.reg(dst))
}

func (armv8) load(addr string, dst int) string  { return fmt.Sprintf("FMOVQ %s, F%d", addr, dst) }
func (armv8) store(src int, addr string) string { return fmt.Sprintf("FMOVQ F%d, %s", src, addr) }
func (armv8) copy(src, dst int) string          { return fmt.Sprintf("VMOV V%d.B16, V%d.B16", src, dst) }

func (v armv8) loadRepeat4(addr string, dst int) string { return v.load(addr, dst) }

func (armv8) reverse(src, dst int) string {
	return fmt.Sprintf("VREV64 V%d.S4, V%d.S4\nVEXT $8, V%[2]d.B16, V%[2]d.B16, V%[2]d.B16", src, dst)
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
