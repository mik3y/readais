//go:build !cgo || nortlsdr

package source

import (
	"errors"
	"io"
)

// RTLSDRSupported reports whether this build can talk to RTL-SDR devices
// directly.
const RTLSDRSupported = false

// OpenRTLSDR always fails in builds made without cgo or with the nortlsdr
// tag.
func OpenRTLSDR(index int, cfg TunerConfig) (io.ReadCloser, error) {
	return nil, errors.New("this build has no RTL-SDR support; rebuild with cgo and librtlsdr, or use rtl_tcp")
}
