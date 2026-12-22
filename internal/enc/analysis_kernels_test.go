package enc

import (
	"math"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// The generated analysis kernels, one list per form in the same order; the
// build-specific test files hold the assembly forms this machine can run
// (asmAnalysisKernels) and the ending of the form the dispatchers must reach
// (dispatchedForm). Every parameter is a pointer to a float32 array.
var (
	analysisKernels = []any{fbFold, fbDCT, mdctLong, mdctShort, aliasOut,
		psyMidSide, psyUnpredict, psyThreshold, psyEntropy,
		psyMidSideShort, psyEnergyShort, psyThresholdShort, psyEntropyShort}
	goAnalysisKernels = []any{fbFoldGo, fbDCTGo, mdctLongGo, mdctShortGo, aliasOutGo,
		psyMidSideGo, psyUnpredictGo, psyThresholdGo, psyEntropyGo,
		psyMidSideShortGo, psyEnergyShortGo, psyThresholdShortGo, psyEntropyShortGo}
)

// funcName is the name of the function f, without its package.
func funcName(f any) string {
	name := runtime.FuncForPC(reflect.ValueOf(f).Pointer()).Name()
	return name[strings.LastIndex(name, ".")+1:]
}

// checkAnalysisKernels runs every assembly form of every kernel on random
// arrays and requires the pure-Go form's results. All arrays are compared, the
// inputs too, and with some guard values around each: a store outside an array,
// to an input, or to a part of an output that the pure-Go form leaves alone
// fails as well. With special set, some values are signed zeros, subnormals,
// huge numbers, infinities or NaN: for half of the kernels one in 64, few enough
// that many results stay finite and are compared bit for bit, for the others one
// in 4, so that they meet each other in one operation.
func checkAnalysisKernels(t *testing.T, seed *uint64, special bool) {
	t.Helper()
	specials := []uint32{0, 1 << 31, 1, 0x80000001, 0x007fffff, 0x7f7fffff, 0xff7fffff, 0x7f800000, 0xff800000, 0x7fc00000}
	const guard = 64 // eight of the widest vectors, so a batch too many starts inside it
	for i, goForm := range goAnalysisKernels {
		sig := reflect.TypeOf(goForm)
		every := 64.0
		if testsignal.LCG(seed) < 0.5 {
			every = 4
		}
		arrays := make([][]float32, sig.NumIn())
		for p := range arrays {
			size := sig.In(p).Elem().Len()
			arrays[p] = make([]float32, guard+size+guard)
			for j := range arrays[p] {
				v := float32(testsignal.LCGSigned(seed))
				if k := int(testsignal.LCG(seed) * every * float64(len(specials))); special && k < len(specials) {
					v = math.Float32frombits(specials[k])
				}
				if j < guard || j >= guard+size {
					v = 12345
				}
				arrays[p][j] = v
			}
		}
		run := func(kernel any) [][]float32 {
			after := make([][]float32, len(arrays))
			args := make([]reflect.Value, len(arrays))
			for p, a := range arrays {
				after[p] = slices.Clone(a)
				args[p] = reflect.ValueOf(after[p][guard:]).Convert(sig.In(p))
			}
			reflect.ValueOf(kernel).Call(args)
			return after
		}
		want := run(goForm)
		for _, form := range asmAnalysisKernels() {
			for p, got := range run(form[i]) {
				for j, g := range got {
					if !sameFloatBits(float64(g), float64(want[p][j])) {
						t.Fatalf("%s parameter %d [%d] = %x, want %x", funcName(form[i]), p, j-guard, g, want[p][j])
					}
				}
			}
		}
	}
}

// TestAnalysisKernelParity requires every assembly form this machine can run to
// match the pure-Go form bit for bit.
func TestAnalysisKernelParity(t *testing.T) {
	seed := uint64(7)
	for i := range 200 {
		checkAnalysisKernels(t, &seed, i%2 == 1)
	}
}

// FuzzAnalysisKernelParity drives the inputs beyond the fixed sweep.
func FuzzAnalysisKernelParity(f *testing.F) {
	f.Add(uint64(1), false)
	f.Add(uint64(2), true)
	f.Fuzz(func(t *testing.T, seed uint64, special bool) {
		checkAnalysisKernels(t, &seed, special)
	})
}

// TestKernelDispatch pins which form the encoder's calls reach. The forms agree
// bit for bit, so no other test can tell when a dispatcher falls back to a
// slower one. Each kernel gets nil pointers, and the fault names the function
// that was running.
func TestKernelDispatch(t *testing.T) {
	for _, kernel := range analysisKernels {
		call := reflect.ValueOf(kernel)
		args := make([]reflect.Value, call.Type().NumIn())
		for i := range args {
			args[i] = reflect.Zero(call.Type().In(i))
		}
		want := funcName(kernel) + dispatchedForm
		if got := faultingFunc(func() { call.Call(args) }); got != want {
			t.Errorf("%s ran %q, want %s", funcName(kernel), got, want)
		}
	}
}

// faultingFunc runs call and returns the name of the function in which it
// dereferenced a nil pointer, "" if it did not.
func faultingFunc(call func()) (name string) {
	defer func() {
		if recover() == nil {
			return
		}
		pcs := make([]uintptr, 32)
		frames := runtime.CallersFrames(pcs[:runtime.Callers(0, pcs)])
		for more := true; more; {
			var fr runtime.Frame
			if fr, more = frames.Next(); strings.HasSuffix(fr.Function, "runtime.sigpanic") {
				next, _ := frames.Next()
				name = next.Function[strings.LastIndex(next.Function, ".")+1:]
				return
			}
		}
	}()
	call()
	return ""
}
