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
