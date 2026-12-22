package main

import (
	"bytes"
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

// TestCheckRefusesUntranslatable requires the generator to refuse, at eight
// lanes, the kernels its package comment names, and to accept their nearest
// valid neighbors.
func TestCheckRefusesUntranslatable(t *testing.T) {
	for _, tc := range []struct {
		name    string
		n, step int
		inPlace bool
		refused bool
	}{
		{"overlapping last batch", 18, 1, false, false},
		{"in place", 16, 1, true, true},
		{"as many elements as lanes", 8, 1, false, false},
		{"fewer elements than lanes", 7, 1, false, true},
		{"repeated table, whole batches", 16, repeat4, false, false},
		{"repeated table, last batch at its start", 12, repeat4, false, false},
		{"repeated table, last batch inside it", 18, repeat4, false, true},
		{"every other element", 16, 2, false, true},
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
			k.store(to, 0, k.load(from, 0, tc.step))
			k.check(8)
		}()
	}
}
