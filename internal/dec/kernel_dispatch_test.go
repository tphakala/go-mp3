//go:build linux || darwin

package dec

import (
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// faultingFunc runs call, which must fault, and returns the name of the
// function the fault happened in. SetPanicOnFault turns the fault into a
// panic; the frame below runtime.sigpanic is the faulting function.
func faultingFunc(t *testing.T, call func()) string {
	t.Helper()
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	var name string
	func() {
		defer func() {
			if recover() == nil {
				return
			}
			pcs := make([]uintptr, 32)
			frames := runtime.CallersFrames(pcs[:runtime.Callers(0, pcs)])
			for more := true; more; {
				var fr runtime.Frame
				fr, more = frames.Next()
				if strings.HasSuffix(fr.Function, "runtime.sigpanic") {
					next, _ := frames.Next()
					name = next.Function[strings.LastIndex(next.Function, ".")+1:]
					return
				}
			}
		}()
		call()
	}()
	if name == "" {
		t.Fatal("call did not fault in a function reached through sigpanic")
	}
	return name
}

// rwSpan maps at least n accessible bytes with an inaccessible page right
// before and right after them, and returns the first byte and the end of the
// accessible span.
func rwSpan(t *testing.T, n int) (lo, hi unsafe.Pointer) {
	t.Helper()
	ps := syscall.Getpagesize()
	body := (n + ps - 1) / ps * ps
	b, err := syscall.Mmap(-1, 0, body+2*ps, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		t.Fatalf("mmap: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Munmap(b) })
	if err := syscall.Mprotect(b[:ps], syscall.PROT_NONE); err != nil {
		t.Fatalf("mprotect: %v", err)
	}
	if err := syscall.Mprotect(b[ps+body:], syscall.PROT_NONE); err != nil {
		t.Fatalf("mprotect: %v", err)
	}
	return unsafe.Pointer(&b[ps]), unsafe.Pointer(&b[ps+body])
}

// noFault runs call and fails the test if it touches memory it may not.
func noFault(t *testing.T, name string, call func()) {
	t.Helper()
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s touched memory outside its buffer: %v", name, r)
		}
	}()
	call()
}

// implName is the name of the function a dispatcher reaches in this build:
// the kernel (its name without the architecture ending) on the default build
// of amd64 and arm64, the pure-Go reference otherwise.
func implName(ref, kernel string) string {
	switch {
	case !asmKernels:
		return ref
	case runtime.GOARCH == "arm64":
		return kernel + "NEON"
	default:
		return kernel + "SSE"
	}
}

// TestKernelDispatch pins which implementation the decoder's call sites
// reach: mp3dSynth for the window loop and mp3dSynthGranule for the DCT-II. A
// kernel and its reference agree bit for bit, so the parity tests cannot tell
// a call site or dispatcher that runs the wrong one. Each call gets a buffer
// that the function under test is the first to touch at an inaccessible
// address: the DCT-II input lies wholly in an inaccessible page and
// mp3dSynthGranule reads it nowhere before the DCT-II, and the first 60 floats
// of lins are inaccessible and only the window loop reads them (mp3dSynth's
// stores start at lins[898] and mp3dSynthPair's reads at lins[60]). The fault
// then names the function that was running.
func TestKernelDispatch(t *testing.T) {
	lo, _ := rwSpan(t, 4*synLinsLen)
	lins := unsafe.Slice((*float32)(unsafe.Add(lo, -4*60)), synLinsLen)
	grbuf := unsafe.Slice((*float32)(unsafe.Add(lo, -4*576)), 576)
	xl := make([]float32, 2*576)
	dstl := make([]float32, 128)
	qmf := make([]float32, 15*64)
	syn := make([]float32, (18+15)*2*32)
	pcm := make([]float32, 576)
	for _, tc := range []struct {
		name string
		call func()
		want string
	}{
		{"mp3dSynth stereo", func() { mp3dSynth(xl, dstl, 2, lins) }, implName("synthLoopStereoGo", "synthLoopStereo")},
		{"mp3dSynth mono", func() { mp3dSynth(xl, dstl, 1, lins) }, implName("synthLoopMonoGo", "synthLoopMono")},
		{"mp3dSynthGranule", func() { mp3dSynthGranule(qmf, grbuf, 18, 1, pcm, syn) }, implName("mp3dDctIIGo", "dctII4")},
	} {
		if got := faultingFunc(t, tc.call); got != tc.want {
			t.Errorf("%s ran %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestKernelBufferEdges runs each kernel with its buffers flush against the
// start, then the end, of an accessible span that inaccessible pages bound,
// so a load or store outside the buffer faults instead of passing unseen.
// lins ends at index 1019, the highest one the window loop reads.
func TestKernelBufferEdges(t *testing.T) {
	const linsRead = synthZOff + 4*14 + 4
	r := gateRNG(11)
	var lins0 [synLinsLen]float32
	for i := range lins0 {
		lins0[i] = r.float(40000)
	}
	var grbuf0 [576]float32
	for i := range grbuf0 {
		grbuf0[i] = r.float(40000)
	}
	for _, atEnd := range []bool{false, true} {
		place := func(size int) unsafe.Pointer {
			lo, hi := rwSpan(t, size)
			if atEnd {
				return unsafe.Add(hi, -size)
			}
			return lo
		}
		lins := (*[synLinsLen]float32)(place(4 * linsRead))
		copy(lins[:linsRead], lins0[:linsRead])

		dst := (*[128]float32)(place(4 * 128))
		var want [128]float32
		noFault(t, "synthLoopStereo", func() { synthLoopStereo(lins, dst) })
		synthLoopStereoGo(&lins0, &want)
		compareBitExact(t, "synthLoopStereo", dst[:], want[:])

		dstMono := (*[64]float32)(place(4 * 64))
		var wantMono [64]float32
		noFault(t, "synthLoopMono", func() { synthLoopMono(lins, dstMono) })
		synthLoopMonoGo(&lins0, &wantMono)
		compareBitExact(t, "synthLoopMono", dstMono[:], wantMono[:])

		grbuf := unsafe.Slice((*float32)(place(4*576)), 576)
		copy(grbuf, grbuf0[:])
		wantDct := grbuf0
		noFault(t, "mp3dDctII", func() { mp3dDctII(grbuf, 18) })
		mp3dDctIIGo(wantDct[:], 18)
		compareBitExact(t, "mp3dDctII", grbuf, wantDct[:])
	}
}
