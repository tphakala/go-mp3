package main

import (
	"fmt"
	"strings"
)

// op is one elementwise operation. Every arithmetic op is a single IEEE 754
// operation on each lane, so a lane computes what the scalar Go form computes.
type op uint8

const (
	opConst   op = iota // imm in every lane
	opLoad              // ref
	opLoad4             // four consecutive elements at ref, taken apart by opPart
	opPart              // element part of args[0], an opLoad4
	opAdd               // args[0] + args[1]
	opSub               // args[0] - args[1]
	opMul               // args[0] * args[1], rounded before any use
	opReverse           // args[0] with its lanes reversed; nothing in scalar terms
	opStore             // ref = args[0]
	opStore4            // four consecutive elements at ref = args
)

// ref names an element of a parameter array: param[off + j*step], j being the
// loop variable. A step of repeat4 stands for param[off + j%4], a table of four
// entries used over and over.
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

// load is param[off + j*step]; a step other than 1, -1 or repeat4 panics, as the
// assembly forms have no instruction for it. With -1 a vector register holds the
// lanes in descending order of j; reverse turns that round before the value
// meets one in ascending order or is stored.
func (k *kernel) load(param string, off, step int) *node {
	if step != 1 && step != -1 && step != repeat4 {
		panic(fmt.Sprintf("%s: load with step %d", k.name, step))
	}
	return k.push(&node{op: opLoad, ref: k.ref(param, off, step)})
}

// load4 is param[off+i + j*stride] for i in 0..3. The groups of four must not
// overlap from one j to the next: a stride below four panics.
func (k *kernel) load4(param string, off, stride int) (r [4]*node) {
	l := k.push(&node{op: opLoad4, ref: k.groups(param, off, stride)})
	for i := range r {
		r[i] = k.push(&node{op: opPart, args: []*node{l}, part: i})
	}
	return r
}

// store writes v to param[off+j].
func (k *kernel) store(param string, off int, v *node) {
	k.push(&node{op: opStore, args: []*node{v}, ref: k.ref(param, off, 1)})
}

// store4 writes v[i] to param[off+i + j*stride], with the stride load4 takes.
func (k *kernel) store4(param string, off, stride int, v []*node) {
	k.push(&node{op: opStore4, args: v, ref: k.groups(param, off, stride)})
}

// groups is the ref of a load4 or store4.
func (k *kernel) groups(param string, off, stride int) ref {
	if stride < 4 {
		panic(fmt.Sprintf("%s: groups of four with stride %d", k.name, stride))
	}
	return k.ref(param, off, stride)
}

func (k *kernel) reverse(a *node) *node { return k.push(&node{op: opReverse, args: []*node{a}}) }

func (k *kernel) add(a, b *node) *node { return k.push(&node{op: opAdd, args: []*node{a, b}}) }
func (k *kernel) sub(a, b *node) *node { return k.push(&node{op: opSub, args: []*node{a, b}}) }
func (k *kernel) mul(a, b *node) *node { return k.push(&node{op: opMul, args: []*node{a, b}}) }

// scale is a times the constant c, rounded to float32.
func (k *kernel) scale(a *node, c float64) *node {
	f := float32(c)
	n, ok := k.consts[f]
	if !ok {
		n = &node{op: opConst, imm: f}
		k.consts[f] = n
	}
	return k.mul(a, n)
}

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
