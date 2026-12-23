package main

import (
	"bytes"
	"math"
	"os"
	"testing"
)

// TestCommittedKernelsMatchGenerator requires the generated files in the parent
// directory to be what the generator writes: neither edited by hand nor left
// behind by a change to a description.
func TestCommittedKernelsMatchGenerator(t *testing.T) {
	for name, want := range generate() {
		got, err := os.ReadFile("../" + name)
		if err != nil {
			t.Error(err)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf(`%s differs from the generator's output; run "go generate ./internal/enc"`, name)
		}
	}
}

// TestCheckRefusesUntranslatable requires the generator to refuse, for AVX2 with
// its eight lanes, the kernels its package comment names, and to accept their
// nearest valid neighbors.
func TestCheckRefusesUntranslatable(t *testing.T) {
	for _, tc := range []struct {
		name    string
		n, step int
		stride  int // if not 0, of a load and a store of groups of four
		inPlace bool
		refused bool
	}{
		{"overlapping last batch", 18, 1, 0, false, false},
		{"in place", 16, 1, 0, true, true},
		{"as many elements as lanes", 8, 1, 0, false, false},
		{"fewer elements than lanes", 7, 1, 0, false, true},
		{"repeated table, whole batches", 16, repeat4, 0, false, false},
		{"repeated table, last batch at its start", 12, repeat4, 0, false, false},
		{"repeated table, last batch inside it", 18, repeat4, 0, false, true},
		{"one element for all", 18, 0, 0, false, false},
		{"every other element", 16, 2, 0, false, true},
		{"groups of four, adjacent", 16, 0, 4, false, false},
		{"groups of four, in place", 16, 0, 4, true, true},
	} {
		from, to := "in", "out"
		if tc.inPlace {
			to = from
		}
		got := refuses(func() {
			k := newKernel("test", tc.n, arr("in", 64), arr("out", 64))
			if tc.stride == 0 {
				k.store(to, 0, k.load(from, 0, tc.step))
			} else {
				v := k.load4(from, 0, tc.stride)
				k.store4(to, 0, tc.stride, v[:])
			}
			assemble(avx2, k, &constPool{})
		})
		if got != tc.refused {
			t.Errorf("%s: refused = %v, want %v", tc.name, got, tc.refused)
		}
	}
}

// TestGroupsOfFourRefuseStride requires load4 and store4 each to refuse a stride
// their package comment names.
func TestGroupsOfFourRefuseStride(t *testing.T) {
	k := newKernel("test", 16, arr("in", 64), arr("out", 64))
	v := k.load4("in", 0, 4)
	for _, stride := range []int{3, 0, -4, repeat4} {
		if !refuses(func() { k.load4("in", 0, stride) }) {
			t.Errorf("load4 took a stride of %d", stride)
		}
		if !refuses(func() { k.store4("out", 0, stride, v[:]) }) {
			t.Errorf("store4 took a stride of %d", stride)
		}
	}
}

// TestStore4TakesFourDifferentValues requires store4 to refuse any other list:
// the assembly forms transpose the values in four registers of their own.
func TestStore4TakesFourDifferentValues(t *testing.T) {
	k := newKernel("test", 16, arr("in", 64), arr("out", 64))
	v := k.load4("in", 0, 4)
	a, b, c, d := v[0], v[1], v[2], v[3]
	for _, tc := range []struct {
		name    string
		values  []*node
		refused bool
	}{
		{"four", []*node{a, b, c, d}, false},
		{"three", []*node{a, b, c}, true},
		{"five", []*node{a, b, c, d, k.sqrt(a)}, true},
		{"first and last the same", []*node{a, b, c, a}, true},
		{"neighbors the same", []*node{a, b, b, c}, true},
	} {
		if got := refuses(func() { k.store4("out", 0, 4, tc.values) }); got != tc.refused {
			t.Errorf("%s: refused = %v, want %v", tc.name, got, tc.refused)
		}
	}
}

// refuses reports whether build panics.
func refuses(build func()) (refused bool) {
	defer func() { refused = recover() != nil }()
	build()
	return false
}

// TestDescriptionRefusesConstants requires the operations that take constants to
// refuse those for which the pure-Go form would compute something else.
func TestDescriptionRefusesConstants(t *testing.T) {
	k := newKernel("test", 8, arr("in", 8))
	x, one := k.load("in", 0, 1), k.constant(1)
	for _, tc := range []struct {
		name    string
		build   func()
		refused bool
	}{
		{"zero", func() { k.constant(0) }, false},
		{"negative zero", func() { k.constant(math.Copysign(0, -1)) }, true},
		{"rounded to negative zero", func() { k.constant(-1e-300) }, true},
		{"rounded to infinity", func() { k.constant(1e300) }, true},
		{"NaN", func() { k.constant(math.NaN()) }, true},
		{"constant and variable", func() { k.div(one, x) }, false},
		{"two constants", func() { k.max(one, one) }, true},
	} {
		if got := refuses(tc.build); got != tc.refused {
			t.Errorf("%s: refused = %v, want %v", tc.name, got, tc.refused)
		}
	}
}
