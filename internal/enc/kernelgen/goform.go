package main

import (
	"fmt"
	"strings"
)

// goForm writes the pure-Go form: the same operations in the same order, every
// product wrapped in float32() so that arm64 cannot fuse it with an addition.
func (k *kernel) goForm() string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n// %sGo is the pure-Go form of %[1]s. The array that %[1]s writes must not\n// overlap one that it reads: the assembly forms may read elements again after\n// they have stored results.\nfunc %[1]sGo(%s) {\nfor j := range %d {\n", k.name, k.signature(), k.n)
	elem := func(r ref, i int) string {
		s := fmt.Sprintf("%s[%d", k.params[r.param].name, r.off+i)
		switch r.step {
		case 0:
		case 1:
			s += "+j"
		case -1:
			s += "-j"
		case repeat4:
			s += "+j&3"
		default:
			s += fmt.Sprintf("+j*%d", r.step)
		}
		return s + "]"
	}
	names := map[*node]string{}
	name := func(n *node) string {
		if n.op == opConst {
			return fmt.Sprintf("%x", n.imm)
		}
		return names[n]
	}
	define := func(n *node, format string, args ...any) {
		names[n] = fmt.Sprintf("t%d", len(names))
		fmt.Fprintf(&b, names[n]+" := "+format+"\n", args...)
	}
	for _, n := range k.nodes {
		switch n.op {
		case opLoad:
			define(n, "%s", elem(n.ref, 0))
		case opLoad4: // read by its parts
		case opPart:
			define(n, "%s", elem(n.args[0].ref, n.part))
		case opAdd:
			define(n, "%s + %s", name(n.args[0]), name(n.args[1]))
		case opSub:
			define(n, "%s - %s", name(n.args[0]), name(n.args[1]))
		case opMul:
			define(n, "float32(%s * %s)", name(n.args[0]), name(n.args[1]))
		case opDiv:
			define(n, "%s / %s", name(n.args[0]), name(n.args[1]))
		case opMin, opMax:
			o := map[op]string{opMin: "<", opMax: ">"}[n.op]
			define(n, "float32(%s)", name(n.args[1]))
			fmt.Fprintf(&b, "if %s %s %s { %[3]s = %[1]s }\n", name(n.args[0]), o, names[n])
		case opSqrt:
			define(n, "float32(math.Sqrt(float64(%s)))", name(n.args[0]))
		case opExponent:
			define(n, "float32(math.Float32bits(%s) >> 23)", name(n.args[0]))
		case opFraction:
			define(n, "float32(math.Float32bits(%s) & (1<<23 - 1))", name(n.args[0]))
		case opReverse:
			names[n] = name(n.args[0])
		case opStore:
			fmt.Fprintf(&b, "%s = %s\n", elem(n.ref, 0), name(n.args[0]))
		case opStore4:
			for i, a := range n.args {
				fmt.Fprintf(&b, "%s = %s\n", elem(n.ref, i), name(a))
			}
		default:
			panic(fmt.Sprint("goForm: op ", n.op))
		}
	}
	b.WriteString("}\n}\n")
	return b.String()
}
