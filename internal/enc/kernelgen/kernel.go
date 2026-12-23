package main

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// op is one elementwise operation. Every arithmetic op is a single IEEE 754
// operation on each lane, so a lane computes what the scalar Go form computes.
type op uint8

const (
	opConst    op = iota // imm in every lane
	opLoad               // ref
	opLoad4              // four consecutive elements at ref, taken apart by opPart
	opPart               // element part of args[0], an opLoad4
	opAdd                // args[0] + args[1]
	opSub                // args[0] - args[1]
	opMul                // args[0] * args[1], rounded before any use
	opDiv                // args[0] / args[1]
	opMin                // args[0] if args[0] < args[1], else args[1]: also for two zeros and for NaN
	opMax                // args[0] if args[0] > args[1], else args[1]: also for two zeros and for NaN
	opSqrt               // square root of args[0]
	opExponent           // the bits of args[0] above its fraction, for a positive number its biased exponent, as a number
	opFraction           // the 23 fraction bits of args[0] as a number
	opReverse            // args[0] with its lanes reversed; nothing in scalar terms
	opStore              // ref = args[0]
	opStore4             // four consecutive elements at ref = args
)

// ref names an element of a parameter array: param[off + j*step], j being the
// loop variable. A step of 0 is the same element for every j, and a step of
// repeat4 stands for param[off + j%4], a table of four entries used over and
// over.
type ref struct {
	param, off, step int
}

const repeat4 = 1 << 20

// node is one operation of a kernel's body and the value it produces.
type node struct {
	op   op
	args []*node
	imm  float32
	ref  ref
	part int
}

// param is a kernel parameter: a pointer to an array of size float32 values.
type param struct {
	name string
	size int
}

// kernel is the loop "for j := range n" around a straight-line body. When n is
// not a multiple of the lane count, the last vector batch starts early and
// recomputes a few elements.
type kernel struct {
	name   string
	n      int
	params []param
	nodes  []*node // in the order the description created them, which is also the order of execution
	consts map[float32]*node
}

func newKernel(name string, n int, params ...param) *kernel {
	return &kernel{name: name, n: n, params: params, consts: map[float32]*node{}}
}

// signature and arguments are the parameter list of the generated functions and
// the matching argument list.
func (k *kernel) signature() string {
	s := make([]string, len(k.params))
	for i, p := range k.params {
		s[i] = fmt.Sprintf("%s *[%d]float32", p.name, p.size)
	}
	return strings.Join(s, ", ")
}

func (k *kernel) arguments() string {
	s := make([]string, len(k.params))
	for i, p := range k.params {
		s[i] = p.name
	}
	return strings.Join(s, ", ")
}

func (k *kernel) push(n *node) *node {
	k.nodes = append(k.nodes, n)
	return n
}

func (k *kernel) ref(name string, off, step int) ref {
	for i, p := range k.params {
		if p.name == name {
			return ref{param: i, off: off, step: step}
		}
	}
	panic(k.name + " has no parameter " + name)
}

// load is param[off + j*step]; a step other than 0, 1, -1 or repeat4 panics, as the
// assembly forms have no instruction for it. With -1 a vector register holds the
// lanes in descending order of j; reverse turns that round before the value
// meets one in ascending order or is stored.
func (k *kernel) load(param string, off, step int) *node {
	if step != 0 && step != 1 && step != -1 && step != repeat4 {
		panic(fmt.Sprintf("%s: load with step %d", k.name, step))
	}
	return k.push(&node{op: opLoad, ref: k.ref(param, off, step)})
}

// load4 is param[off+i + j*stride] for i in 0..3.
func (k *kernel) load4(param string, off, stride int) (r [4]*node) {
	k.checkStride(stride)
	l := k.push(&node{op: opLoad4, ref: k.ref(param, off, stride)})
	for i := range r {
		r[i] = k.push(&node{op: opPart, args: []*node{l}, part: i})
	}
	return r
}

// store writes v to param[off+j].
func (k *kernel) store(param string, off int, v *node) {
	k.push(&node{op: opStore, args: []*node{v}, ref: k.ref(param, off, 1)})
}

// store4 writes v[i] to param[off+i + j*stride]. It panics unless v holds four
// different values: the assembly forms transpose them in a register each.
func (k *kernel) store4(param string, off, stride int, v []*node) {
	k.checkStride(stride)
	for i, a := range v {
		if slices.Contains(v[:i], a) {
			panic(k.name + ": store4 of the same value twice")
		}
	}
	if len(v) != 4 {
		panic(fmt.Sprintf("%s: store4 of %d values", k.name, len(v)))
	}
	k.push(&node{op: opStore4, args: v, ref: k.ref(param, off, stride)})
}

// checkStride panics on a stride below 4, which load4 and store4 do not support:
// groups 1 to 3 elements apart overlap, and stored that way the assembly forms may
// leave other values than the Go form. repeat4 marks a table and is no stride.
func (k *kernel) checkStride(stride int) {
	if stride < 4 || stride == repeat4 {
		panic(fmt.Sprintf("%s: groups of four with stride %d", k.name, stride))
	}
}

func (k *kernel) reverse(a *node) *node { return k.push(&node{op: opReverse, args: []*node{a}}) }

// binary appends an operation on two values. Two constants panic: Go would
// evaluate the expression exactly instead of in float32.
func (k *kernel) binary(o op, a, b *node) *node {
	if a.op == opConst && b.op == opConst {
		panic(k.name + ": an operation on two constants")
	}
	return k.push(&node{op: o, args: []*node{a, b}})
}

func (k *kernel) add(a, b *node) *node { return k.binary(opAdd, a, b) }
func (k *kernel) sub(a, b *node) *node { return k.binary(opSub, a, b) }
func (k *kernel) mul(a, b *node) *node { return k.binary(opMul, a, b) }
func (k *kernel) div(a, b *node) *node { return k.binary(opDiv, a, b) }
func (k *kernel) min(a, b *node) *node { return k.binary(opMin, a, b) }
func (k *kernel) max(a, b *node) *node { return k.binary(opMax, a, b) }

func (k *kernel) sqrt(a *node) *node     { return k.push(&node{op: opSqrt, args: []*node{a}}) }
func (k *kernel) exponent(a *node) *node { return k.push(&node{op: opExponent, args: []*node{a}}) }
func (k *kernel) fraction(a *node) *node { return k.push(&node{op: opFraction, args: []*node{a}}) }

// constant is c rounded to float32. Go source has no literal for a negative
// zero, an infinity or NaN, so these panic.
func (k *kernel) constant(c float64) *node {
	f := float32(c)
	if v := float64(f); math.IsNaN(v) || math.IsInf(v, 0) || v == 0 && math.Signbit(v) {
		panic(fmt.Sprintf("%s: constant %v", k.name, f))
	}
	n, ok := k.consts[f]
	if !ok {
		n = &node{op: opConst, imm: f}
		k.consts[f] = n
	}
	return n
}

// scale is a times the constant c, rounded to float32.
func (k *kernel) scale(a *node, c float64) *node { return k.mul(a, k.constant(c)) }

// check panics on a kernel the assembly forms could not compute.
func (k *kernel) check(lanes int) {
	if k.n < lanes {
		panic(k.name + ": fewer elements than lanes")
	}
	loaded := map[int]bool{}
	for _, n := range k.nodes {
		if n.op == opLoad || n.op == opLoad4 {
			loaded[n.ref.param] = true
		}
	}
	for _, n := range k.nodes {
		if n.op == opLoad && n.ref.step == repeat4 && k.n%4 != 0 {
			panic(k.name + ": the last batch would start inside a repeated table")
		}
		if (n.op == opStore || n.op == opStore4) && loaded[n.ref.param] {
			panic(k.name + ": loads from an array it stores to")
		}
	}
}
