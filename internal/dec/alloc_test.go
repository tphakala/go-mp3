package dec

import "testing"

// TestDecodeSteadyStateAllocs pins the decoder to zero heap allocations per
// DecodeFrame in steady state. Upstream keeps its scratch (mp3dec_scratch_t) on
// the caller's stack and its persistent state (mp3dec_t) caller-owned, so a
// faithful port must not allocate per frame either: Decoder holds the scratch
// and all persistent buffers as fields (see decoder.go), and DecodeFrame writes
// into caller-provided pcm/info, so the only bitstream readers it builds
// (bits.Reader values over slices of mp3 and the reused scratch.maindata) stay
// on the stack.
//
// A warmup call primes the fast-path header cache so the measured runs take the
// steady-state path (fast-path hit, no reset/resync). Any nonzero result means
// the hot path grew a per-call allocation and must be moved back into a reused
// Decoder field; go build -gcflags=-m localizes the escape.
//
// The second row decodes an MPEG-2.5 8 kHz mixed-block frame (craftedInputs),
// whose reorder goes through l3ReorderSpill and its stack-staged layout, so a
// stage that escapes to the heap fails here too.
func TestDecodeSteadyStateAllocs(t *testing.T) {
	tests := []struct {
		name string
		data []byte
	}{
		{"sine44s_128", readFile(t, "../../testdata/fixtures/sine44s_128.mp3")},
		{"crafted-mixed8k", craftedInputs()[0].data},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := NewDecoder()
			pcm := make([]float32, maxSamplesPerFrame)
			var info FrameInfo

			// Warmup: prime the fast-path header cache. It must decode a frame,
			// or a row that decodes nothing would pass with zero allocations.
			n := d.DecodeFrame(tt.data, pcm, &info)
			if want := int(hdrFrameSamples(tt.data[info.FrameOffset:])); n != want {
				t.Fatalf("warmup decoded %d samples, want %d", n, want)
			}

			avg := testing.AllocsPerRun(50, func() {
				d.DecodeFrame(tt.data, pcm, &info)
			})
			if avg != 0 {
				t.Fatalf("steady-state allocs = %v, want 0", avg)
			}
		})
	}
}
