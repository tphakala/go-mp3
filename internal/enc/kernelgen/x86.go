package main

import "fmt"

// x86 writes AVX2 instructions, or their two-operand SSE2 forms.
type x86 struct{ avx bool }

var (
	avx2 = newX86("AVX2", 8, x86{avx: true}, "VZEROUPPER")
	sse2 = newX86("SSE2", 4, x86{}, "")
)

func newX86(name string, lanes int, i x86, exit string) *target {
	return &target{
		isa: i, name: name, lanes: lanes, regs: 16,
		pointers: []string{"DI", "SI", "DX", "R8", "R9", "R10", "R11"},
		constant: "analysisConst" + name + "<>+%d(SB)",
		slot:     "%d(R12)",
		setSlots: "LEAQ 31(SP), R12\nANDQ $~31, R12",
		mov:      "MOVQ", add: "ADDQ", sub: "SUBQ",
		setCount: "MOVQ $%d, CX", decCount: "DECQ CX", last: "CMPQ CX, $1",
		jumpEq: "JEQ", jumpNe: "JNE", jump: "JMP",
		exit: exit,
	}
}

func (x x86) reg(r int) string {
	if x.avx {
		return fmt.Sprintf("Y%d", r)
	}
	return fmt.Sprintf("X%d", r)
}

// ins is dst = a op src. The SSE2 form overwrites its first operand, so it
// takes a copy of a; src must not be dst unless it is a.
func (x x86) ins(name string, a int, src string, dst int) string {
	if x.avx {
		return fmt.Sprintf("V%s %s, %s, %s", name, src, x.reg(a), x.reg(dst))
	}
	s := fmt.Sprintf("%s %s, %s", name, src, x.reg(dst))
	if a != dst {
		s = x.copy(a, dst) + "\n" + s
	}
	return s
}

// move is an instruction with one source, which only the prefix sets apart.
func (x x86) move(name, src, dst string) string {
	if x.avx {
		name = "V" + name
	}
	return fmt.Sprintf("%s %s, %s", name, src, dst)
}

func (x x86) operand(addr string, aligned bool) string {
	if x.avx || aligned { // SSE2 instructions fault on an unaligned operand
		return addr
	}
	return ""
}

func (x x86) arith(o op, a int, src string, dst int) string {
	return x.ins(map[op]string{opAdd: "ADDPS", opSub: "SUBPS", opMul: "MULPS",
		opDiv: "DIVPS", opMin: "MINPS", opMax: "MAXPS"}[o], a, src, dst)
}

func (x x86) arithDistinct(op) bool { return false }

func (x x86) unary(o op, src, dst int) string {
	switch o {
	case opSqrt:
		return x.move("SQRTPS", x.reg(src), x.reg(dst))
	case opExponent:
		return x.shift("RL", 23, src, dst) + "\n" + x.toFloat(dst)
	case opFraction: // shift the bits above it out and come back
		return x.shift("LL", 9, src, dst) + "\n" + x.shift("RL", 9, dst, dst) + "\n" + x.toFloat(dst)
	case opReverse:
		if x.avx {
			return fmt.Sprintf("VPERM2F128 $1, Y%d, Y%[1]d, Y%[2]d\nVPERMILPS $0x1b, Y%[2]d, Y%[2]d", src, dst)
		}
		return fmt.Sprintf("PSHUFD $0x1b, X%d, X%d", src, dst)
	default:
		panic(fmt.Sprint("x86: unary op ", o))
	}
}

// shift shifts each lane left ("LL") or right ("RL").
func (x x86) shift(dir string, bits, src, dst int) string {
	if x.avx {
		return fmt.Sprintf("VPS%sD $%d, Y%d, Y%d", dir, bits, src, dst)
	}
	s := fmt.Sprintf("PS%sL $%d, X%d", dir, bits, dst)
	if src != dst {
		s = x.copy(src, dst) + "\n" + s
	}
	return s
}

// toFloat converts each lane from a 32-bit integer.
func (x x86) toFloat(r int) string {
	if x.avx {
		return fmt.Sprintf("VCVTDQ2PS Y%d, Y%[1]d", r)
	}
	return fmt.Sprintf("CVTPL2PS X%d, X%[1]d", r)
}

func (x x86) load(addr string, dst int) string  { return x.move("MOVUPS", addr, x.reg(dst)) }
func (x x86) store(src int, addr string) string { return x.move("MOVUPS", x.reg(src), addr) }
func (x x86) copy(src, dst int) string          { return x.move("MOVAPS", x.reg(src), x.reg(dst)) }

func (x x86) loadRepeat4(addr string, dst int) string {
	if x.avx {
		return fmt.Sprintf("VBROADCASTF128 %s, Y%d", addr, dst)
	}
	return x.load(addr, dst)
}

func (x x86) loadSame(addr string, dst int) string {
	if x.avx {
		return fmt.Sprintf("VBROADCASTSS %s, Y%d", addr, dst)
	}
	return fmt.Sprintf("MOVSS %s, X%d\nSHUFPS $0, X%[2]d, X%[2]d", addr, dst)
}

func (x x86) zip(high, pairs bool, a, b, dst int) string {
	name := map[[2]bool]string{
		{false, false}: "UNPCKLPS", {true, false}: "UNPCKHPS",
		{false, true}: "UNPCKLPD", {true, true}: "UNPCKHPD",
	}[[2]bool{high, pairs}]
	return x.ins(name, a, x.reg(b), dst)
}

func (x x86) loadRow(row func(int) string, i, dst int) string {
	s := x.move("MOVUPS", row(i), fmt.Sprintf("X%d", dst))
	if x.avx {
		s += fmt.Sprintf("\nVINSERTF128 $1, %s, Y%d, Y%[2]d", row(i+4), dst)
	}
	return s
}

func (x x86) storeRow(src int, row func(int) string, i int) string {
	s := x.move("MOVUPS", fmt.Sprintf("X%d", src), row(i))
	if x.avx {
		s += fmt.Sprintf("\nVEXTRACTF128 $1, Y%d, %s", src, row(i+4))
	}
	return s
}
