package enc

import (
	"math"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// The generated analysis kernels, one list per form in the same order; the
// build-specific test files hold the assembly forms this machine can run
// (asmAnalysisKernels) and the ending of the form the dispatchers must reach
// (dispatchedForm). Every parameter is a pointer to a float32 array, the last
// one the output.
var (
	analysisKernels   = []any{fbFold, fbDCT, mdctLong, mdctShort, aliasOut}
	goAnalysisKernels = []any{fbFoldGo, fbDCTGo, mdctLongGo, mdctShortGo, aliasOutGo}
)

// funcName is the name of the function f, without its package.
func funcName(f any) string {
	name := runtime.FuncForPC(reflect.ValueOf(f).Pointer()).Name()
	return name[strings.LastIndex(name, ".")+1:]
}

// checkAnalysisKernels runs every assembly form of every kernel on random input
// and requires the pure-Go form's result. The whole buffer around the output is
// compared, so a store outside the array, or to a part of it that the pure-Go
// form leaves alone, fails too. With special set, one input value in 64 is a
// signed zero, a subnormal, a huge number, an infinity or NaN: few enough that
// most results stay finite and are compared bit for bit.
func checkAnalysisKernels(t *testing.T, seed *uint64, special bool) {
	t.Helper()
	specials := []uint32{0, 1 << 31, 1, 0x80000001, 0x007fffff, 0x7f7fffff, 0xff7fffff, 0x7f800000, 0xff800000, 0x7fc00000}
	const guard = 64 // more than one row of any kernel's output
	for i, goForm := range goAnalysisKernels {
		sig := reflect.TypeOf(goForm)
		array := func(param int, s []float32) reflect.Value {
			return reflect.ValueOf(s).Convert(sig.In(param))
		}
		size := func(param int) int { return sig.In(param).Elem().Len() }
		last := sig.NumIn() - 1

		args := make([]reflect.Value, last+1)
		for p := range last {
			in := make([]float32, size(p))
			for j := range in {
				in[j] = float32(testsignal.LCGSigned(seed))
				if k := int(testsignal.LCG(seed) * 64 * float64(len(specials))); special && k < len(specials) {
					in[j] = math.Float32frombits(specials[k])
				}
			}
			args[p] = array(p, in)
		}
		run := func(kernel any) []float32 {
			buf := make([]float32, guard+size(last)+guard)
			for j := range buf {
				buf[j] = 12345
			}
			args[last] = array(last, buf[guard:])
			reflect.ValueOf(kernel).Call(args)
			return buf
		}
		want := run(goForm)
		for _, form := range asmAnalysisKernels() {
			for j, got := range run(form[i]) {
				if !sameFloatBits(float64(got), float64(want[j])) {
					t.Fatalf("%s out[%d] = %x, want %x", funcName(form[i]), j-guard, got, want[j])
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
