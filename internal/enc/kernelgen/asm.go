package main

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// target describes one instruction set to the register allocator and the loop
// writer. What the instructions look like is behind isa.
type target struct {
	isa
	name     string // suffix of the function names
	lanes    int    // float32 values per vector register
	regs     int
	pointers []string // registers free for addresses

	constant string // address of a constant, given its byte offset in the pool
	slot     string // address of a spill slot, given its byte offset
	setPool  string // points a register at the pool, where constant needs one
	setSlots string // points a register at the slots, where slot needs one

	mov, add, sub            string // on address registers
	setCount, decCount, last string // load the batch counter, decrement it, compare it with 1
	jumpEq, jumpNe, jump     string
	exit                     string // instruction before the return
}

// isa writes instructions, one per line. Registers are given by number.
type isa interface {
	reg(r int) string
	// operand returns addr if an arithmetic instruction can take its second
	// operand from there, aligned to the vector size or not, else "".
	operand(addr string, aligned bool) string
	// arith is dst = a o src. src is a register's name or what operand returned;
	// it is not dst's unless it is a's too.
	arith(o op, a int, src string, dst int) string
	// arithDistinct reports whether arith needs a dst that is neither a nor src.
	arithDistinct(o op) bool
	unary(o op, src, dst int) string // opReverse included
	load(addr string, dst int) string
	store(src int, addr string) string
	loadRepeat4(addr string, dst int) string
	loadSame(addr string, dst int) string // one element into every lane
	copy(src, dst int) string
	// zip interleaves the low or high halves of a and b, by single lanes or by
	// pairs, within every group of four lanes.
	zip(high, pairs bool, a, b, dst int) string
	// loadRow and storeRow move four elements of row i, and of row i+4 where
	// a register holds eight lanes.
	loadRow(row func(i int) string, i, dst int) string
	storeRow(src int, row func(i int) string, i int) string
}

// constPool collects the constants of one target, each stored once per lane.
type constPool struct{ vals []uint32 }

func (t *target) poolName() string { return "analysisConst" + t.name + "<>" }

func (p *constPool) offset(f float32, t *target) int {
	b := math.Float32bits(f)
	i := slices.Index(p.vals, b)
	if i < 0 {
		i = len(p.vals)
		p.vals = append(p.vals, b)
	}
	return i * t.lanes * 4
}

func (p *constPool) data(t *target) string {
	var b strings.Builder
	b.WriteString("\n")
	for i, v := range p.vals {
		for j := 0; j < t.lanes; j += 2 {
			fmt.Fprintf(&b, "DATA %s+%d(SB)/8, $0x%08x%08x\n", t.poolName(), (i*t.lanes+j)*4, v, v)
		}
	}
	fmt.Fprintf(&b, "GLOBL %s(SB), RODATA|NOPTR, $%d\n", t.poolName(), len(p.vals)*t.lanes*4)
	return b.String()
}

// stream is a sequence of references that advance together and so share one
// address register.
type stream struct{ param, step int }

// emitter writes the body of one batch, giving registers to values as it goes.
// A value stays in its register until its last use; when none is free, the one
// whose next use is furthest away gives way. Constants and loads are fetched at
// their first use, and again instead of being spilled.
type emitter struct {
	*target
	k       *kernel
	pool    *constPool
	out     []string
	now     int             // index of the current node
	uses    map[*node][]int // indices of the nodes that read a value
	regOf   map[*node]int
	slotOf  map[*node]int
	held    []*node // value in each register
	free    []int   // stack of free registers
	pinned  map[int]bool
	slots   int
	streams []stream
}

// assemble returns the assembly function of k for t.
func assemble(t *target, k *kernel, pool *constPool) string {
	k.check(t.lanes)
	e := &emitter{target: t, k: k, pool: pool, uses: map[*node][]int{}, regOf: map[*node]int{},
		slotOf: map[*node]int{}, held: make([]*node, t.regs)}
	for r := range t.regs {
		e.free = append(e.free, t.regs-1-r)
	}
	for i, n := range k.nodes {
		for _, a := range n.args {
			e.uses[a] = append(e.uses[a], i)
		}
	}
	for i, n := range k.nodes {
		e.now, e.pinned = i, map[int]bool{}
		e.node(n)
	}
	return e.function()
}

func (e *emitter) emit(lines string) { e.out = append(e.out, lines) }

// node writes the instructions of n.
func (e *emitter) node(n *node) {
	switch n.op {
	case opLoad, opPart: // fetched at first use; bound by opLoad4
	case opAdd, opSub, opMul, opDiv, opMin, opMax:
		e.arithmetic(n)
	case opSqrt, opExponent, opFraction, opReverse:
		a := e.inReg(n.args[0])
		e.done(n.args[0])
		d := e.alloc()
		e.emit(e.unary(n.op, a, d))
		e.bind(n, d)
	case opLoad4:
		e.loadFour(n)
	case opStore4:
		e.storeFour(n)
	case opStore:
		e.emit(e.store(e.inReg(n.args[0]), e.addr(n.ref, 0)))
		e.done(n.args[0])
	default:
		panic(fmt.Sprint("asm: op ", n.op))
	}
}

func (e *emitter) arithmetic(n *node) {
	a, b := n.args[0], n.args[1]
	commutes := n.op == opAdd || n.op == opMul
	if commutes && e.inMemory(b) == "" && (e.inMemory(a) != "" || e.isLastUse(b) && !e.isLastUse(a)) {
		a, b = b, a // take the operand from memory, or overwrite the one not needed again
	}
	ra, src := e.inReg(a), e.inMemory(b)
	if src == "" {
		src = e.reg(e.inReg(b))
	}
	// a's register may be the result's unless the instructions rule that out;
	// b's may not: b is released later.
	distinct := e.arithDistinct(n.op)
	if !distinct {
		e.done(a)
	}
	d := e.alloc()
	if distinct {
		e.done(a)
	}
	e.done(b)
	e.emit(e.arith(n.op, ra, src, d))
	e.bind(n, d)
}

// loadFour loads four rows per group of four lanes and transposes them, so
// that every register holds one element of all lanes.
func (e *emitter) loadFour(n *node) {
	var r [4]int
	for i := range r {
		r[i] = e.alloc()
		e.emit(e.loadRow(e.row(n.ref), i, r[i]))
	}
	r = e.transpose(r)
	for _, p := range e.k.nodes {
		if p.op == opPart && p.args[0] == n {
			e.bind(p, r[p.part])
		}
	}
}

func (e *emitter) storeFour(n *node) {
	var r [4]int
	for i, a := range n.args {
		r[i] = e.inReg(a)
	}
	for i, a := range n.args { // the transposition overwrites its registers
		if e.isLastUse(a) {
			delete(e.regOf, a)
			e.held[r[i]] = nil
			continue
		}
		c := e.alloc()
		e.emit(e.copy(r[i], c))
		r[i] = c
	}
	for i, c := range e.transpose(r) {
		e.emit(e.storeRow(c, e.row(n.ref), i))
		e.release(c)
	}
}

func (e *emitter) row(r ref) func(i int) string {
	return func(i int) string { return e.addr(r, i*r.step) }
}

// transpose turns four rows into columns within every group of four lanes, in
// place.
func (e *emitter) transpose(r [4]int) [4]int {
	t0, t1 := e.alloc(), e.alloc()
	e.emit(e.zip(true, false, r[0], r[1], t0))
	e.emit(e.zip(false, false, r[0], r[1], r[0]))
	e.emit(e.zip(true, false, r[2], r[3], t1))
	e.emit(e.zip(false, false, r[2], r[3], r[2]))
	e.emit(e.zip(false, true, r[0], r[2], r[1]))
	e.emit(e.zip(true, true, r[0], r[2], r[3]))
	e.emit(e.zip(false, true, t0, t1, r[0]))
	e.emit(e.zip(true, true, t0, t1, r[2]))
	e.release(t0)
	e.release(t1)
	return [4]int{r[1], r[3], r[0], r[2]}
}

// nextUse returns the index of the first node from i on that reads n,
// math.MaxInt if there is none.
func (e *emitter) nextUse(n *node, i int) int {
	for _, u := range e.uses[n] {
		if u >= i {
			return u
		}
	}
	return math.MaxInt
}

func (e *emitter) isLastUse(n *node) bool { return e.nextUse(n, e.now+1) == math.MaxInt }

// alloc returns a free register, evicting the value used furthest away if
// there is none.
func (e *emitter) alloc() int {
	if len(e.free) == 0 {
		e.evict()
	}
	r := e.free[len(e.free)-1]
	e.free = e.free[:len(e.free)-1]
	e.pinned[r] = true
	return r
}

func (e *emitter) evict() {
	best, furthest := -1, -1
	for r, n := range e.held {
		if n == nil || e.pinned[r] {
			continue
		}
		if u := e.nextUse(n, e.now); u > furthest {
			best, furthest = r, u
		}
	}
	if best < 0 {
		panic(e.k.name + ": out of registers")
	}
	n := e.held[best]
	if _, spilled := e.slotOf[n]; !spilled && n.op != opConst && n.op != opLoad {
		e.slotOf[n] = e.slots
		e.slots++
		e.emit(e.store(best, e.home(n)))
	}
	delete(e.regOf, n)
	e.release(best)
}

func (e *emitter) release(r int) {
	e.held[r] = nil
	delete(e.pinned, r)
	e.free = append(e.free, r)
}

func (e *emitter) bind(n *node, r int) {
	e.held[r] = n
	e.regOf[n] = r
}

// done releases the register of an operand of the current node whose last use
// this is.
func (e *emitter) done(n *node) {
	if r, ok := e.regOf[n]; ok && e.isLastUse(n) {
		delete(e.regOf, n)
		e.release(r)
	}
}

// home is the address of n in memory: in the constant pool, in the array it is
// loaded from, or in its spill slot.
func (e *emitter) home(n *node) string {
	if n.op == opConst {
		return fmt.Sprintf(e.constant, e.pool.offset(n.imm, e.target))
	}
	if n.op == opLoad {
		return e.addr(n.ref, 0)
	}
	slot, ok := e.slotOf[n]
	if !ok {
		panic(fmt.Sprintf("%s: a value of op %d is neither in a register nor in memory", e.k.name, n.op))
	}
	return fmt.Sprintf(e.slot, slot*e.lanes*4)
}

// inReg returns the register that holds n, loading it if necessary.
func (e *emitter) inReg(n *node) int {
	if r, ok := e.regOf[n]; ok {
		e.pinned[r] = true
		return r
	}
	r := e.alloc()
	load := e.load
	if n.op == opLoad && n.ref.step == repeat4 {
		load = e.loadRepeat4
	} else if n.op == opLoad && n.ref.step == 0 {
		load = e.loadSame
	}
	e.emit(load(e.home(n), r))
	e.bind(n, r)
	return r
}

// inMemory returns the address of n if it is not in a register and an
// arithmetic instruction should read it from memory, else "".
func (e *emitter) inMemory(n *node) string {
	if _, ok := e.regOf[n]; ok {
		return ""
	}
	if n.op == opLoad && (n.ref.step == repeat4 || n.ref.step == 0 || !e.isLastUse(n)) {
		return ""
	}
	return e.operand(e.home(n), n.op != opLoad)
}

// addr is the address of the batch's elements at r, moved by a number of
// elements. For a descending reference that is its last element.
func (e *emitter) addr(r ref, move int) string {
	s := stream{r.param, r.step}
	i := slices.Index(e.streams, s)
	if i < 0 {
		i = len(e.streams)
		e.streams = append(e.streams, s)
	}
	if i >= len(e.pointers) {
		panic(e.k.name + ": out of address registers")
	}
	off := r.off + move
	if r.step == -1 {
		off -= e.lanes - 1
	}
	return fmt.Sprintf("%d(%s)", off*4, e.pointers[i])
}

// function wraps the body in the loop over the batches.
func (e *emitter) function() string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, "\t"+format+"\n", args...) }
	lines := func(s string) {
		for l := range strings.SplitSeq(s, "\n") {
			p("%s", l)
		}
	}

	frame, flag := 0, "NOSPLIT"
	if e.slots > 0 {
		frame, flag = e.slots*e.lanes*4+32, "0" // 32 bytes to align the slots
	}
	fmt.Fprintf(&b, "\n// func %s%s(%s)\nTEXT ·%[1]s%[2]s(SB), %[4]s, $%d-%d\n",
		e.k.name, e.name, e.k.signature(), flag, frame, 8*len(e.k.params))
	for i, s := range e.streams {
		p("%s %s+%d(FP), %s", e.mov, e.k.params[s.param].name, 8*s.param, e.pointers[i])
	}
	if e.setPool != "" {
		p("%s", e.setPool)
	}
	if e.setSlots != "" && e.slots > 0 {
		lines(e.setSlots)
	}

	// advance moves every pointer by a number of elements of the loop.
	advance := func(elems int) {
		for i, s := range e.streams {
			bytes := elems * s.step * 4
			switch {
			case s.step == repeat4: // stands still, as does a step of 0
			case bytes > 0:
				p("%s $%d, %s", e.add, bytes, e.pointers[i])
			case bytes < 0:
				p("%s $%d, %s", e.sub, -bytes, e.pointers[i])
			}
		}
	}
	batches := (e.k.n + e.lanes - 1) / e.lanes
	overlap := batches*e.lanes - e.k.n
	p(e.setCount, batches)
	b.WriteString("\nloop:\n")
	for _, l := range e.out {
		lines(l)
	}
	advance(e.lanes)
	p("%s", e.decCount)
	if overlap == 0 {
		p("%s loop", e.jumpNe)
	} else {
		p("%s done", e.jumpEq)
		p("%s", e.last)
		p("%s loop", e.jumpNe)
		p("// The last batch starts %d elements early and recomputes them.", overlap)
		advance(-overlap)
		p("%s loop", e.jump)
		b.WriteString("\ndone:\n")
	}
	if e.exit != "" {
		p("%s", e.exit)
	}
	p("RET")
	return b.String()
}
