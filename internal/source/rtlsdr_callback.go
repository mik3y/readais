//go:build cgo && !nortlsdr

package source

// The exported callback lives in a file of its own because cgo does not
// allow C definitions, which rtlsdr.go has, in a file that exports a Go
// function to C.

/*
#include <stdint.h>
*/
import "C"

import (
	"runtime/cgo"
	"unsafe"
)

// readaisSamples is called by librtlsdr, on its reading thread, with each
// block of samples. ctx carries the handle of the rtlsdr the block is for.
//
//export readaisSamples
func readaisSamples(buf *C.uchar, length C.uint32_t, ctx unsafe.Pointer) {
	r := cgo.Handle(uintptr(ctx)).Value().(*rtlsdr)
	r.deliver(unsafe.Slice((*byte)(unsafe.Pointer(buf)), int(length)))
}
