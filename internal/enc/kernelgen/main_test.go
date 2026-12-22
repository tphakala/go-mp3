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
		n, step int // a step of 0 stands for groups of four, stride apart
		stride  int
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
		{"every other element", 16, 2, 0, false, true},
		{"groups of four, adjacent", 16, 0, 4, false, false},
		{"groups of four, in place", 16, 0, 4, true, true},
	} {
		func() {
			defer func() {
				if refused := recover() != nil; refused != tc.refused {
					t.Errorf("%s: refused = %v, want %v", tc.name, refused, tc.refused)
				}
			}()
			from, to := "in", "out"
			if tc.inPlace {
				to = from
			}
			k := newKernel("test", tc.n, arr("in", 64), arr("out", 64))
			if tc.step == 0 {
				v := k.load4(from, 0, tc.stride)
				k.store4(to, 0, tc.stride, v[:])
			} else {
				k.store(to, 0, k.load(from, 0, tc.step))
			}
			assemble(avx2, k, &constPool{})
		}()
	}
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
		func() {
			defer func() {
				if refused := recover() != nil; refused != tc.refused {
					t.Errorf("%s: refused = %v, want %v", tc.name, refused, tc.refused)
				}
			}()
			tc.build()
		}()
	}
}
