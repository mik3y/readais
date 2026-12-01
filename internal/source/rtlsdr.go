//go:build cgo && !nortlsdr

package source

/*
#cgo pkg-config: librtlsdr
#include <stdlib.h>
#include <rtl-sdr.h>
*/
import "C"

import (
	"errors"
	"fmt"
	"io"
	"math"
	"unsafe"
)

// RTLSDRSupported reports whether this build can talk to RTL-SDR devices
// directly.
const RTLSDRSupported = true

type rtlsdr struct {
	dev *C.rtlsdr_dev_t
}

// OpenRTLSDR opens the RTL-SDR device with the given index (0 is the first
// one plugged in) and starts it sampling.
func OpenRTLSDR(index int, cfg TunerConfig) (io.ReadCloser, error) {
	count := int(C.rtlsdr_get_device_count())
	if count == 0 {
		return nil, errors.New("no RTL-SDR devices found")
	}
	if index < 0 || index >= count {
		return nil, fmt.Errorf("RTL-SDR device %d does not exist (%d found)", index, count)
	}
	var dev *C.rtlsdr_dev_t
	if rc := C.rtlsdr_open(&dev, C.uint32_t(index)); rc != 0 {
		return nil, fmt.Errorf("opening RTL-SDR device %d failed (code %d); is another program using it?", index, int(rc))
	}
	r := &rtlsdr{dev: dev}
	if err := r.configure(cfg); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

func (r *rtlsdr) configure(cfg TunerConfig) error {
	if rc := C.rtlsdr_set_sample_rate(r.dev, C.uint32_t(cfg.SampleRate)); rc != 0 {
		return fmt.Errorf("setting sample rate %d failed (code %d)", cfg.SampleRate, int(rc))
	}
	if rc := C.rtlsdr_set_center_freq(r.dev, C.uint32_t(cfg.Frequency)); rc != 0 {
		return fmt.Errorf("tuning to %d Hz failed (code %d)", cfg.Frequency, int(rc))
	}
	// librtlsdr returns -2 when the correction is already the value asked
	// for, which is the case for 0 on a fresh device.
	if rc := C.rtlsdr_set_freq_correction(r.dev, C.int(cfg.PPM)); rc != 0 && rc != -2 {
		return fmt.Errorf("setting frequency correction %d ppm failed (code %d)", cfg.PPM, int(rc))
	}
	if cfg.AutoGain {
		if rc := C.rtlsdr_set_tuner_gain_mode(r.dev, 0); rc != 0 {
			return fmt.Errorf("enabling automatic gain failed (code %d)", int(rc))
		}
	} else {
		if rc := C.rtlsdr_set_tuner_gain_mode(r.dev, 1); rc != 0 {
			return fmt.Errorf("enabling manual gain failed (code %d)", int(rc))
		}
		gain := r.nearestGain(int(math.Round(cfg.Gain * 10)))
		if rc := C.rtlsdr_set_tuner_gain(r.dev, C.int(gain)); rc != 0 {
			return fmt.Errorf("setting gain %.1f dB failed (code %d)", float64(gain)/10, int(rc))
		}
	}
	if rc := C.rtlsdr_reset_buffer(r.dev); rc != 0 {
		return fmt.Errorf("resetting the sample buffer failed (code %d)", int(rc))
	}
	return nil
}

// nearestGain picks the gain the tuner supports that is closest to want.
// Both are in tenths of a dB; tuners only accept values from a fixed list.
func (r *rtlsdr) nearestGain(want int) int {
	n := int(C.rtlsdr_get_tuner_gains(r.dev, nil))
	if n <= 0 {
		return want
	}
	gains := make([]C.int, n)
	C.rtlsdr_get_tuner_gains(r.dev, &gains[0])
	best := int(gains[0])
	for _, g := range gains {
		if abs(int(g)-want) < abs(best-want) {
			best = int(g)
		}
	}
	return best
}

func (r *rtlsdr) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.dev == nil {
		return 0, errors.New("RTL-SDR device is closed")
	}
	// The USB layer wants requests in multiples of 512 bytes.
	want := len(p)
	if want >= 512 {
		want -= want % 512
	}
	var n C.int
	if rc := C.rtlsdr_read_sync(r.dev, unsafe.Pointer(&p[0]), C.int(want), &n); rc != 0 {
		return 0, fmt.Errorf("reading from RTL-SDR failed (code %d)", int(rc))
	}
	if n == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	return int(n), nil
}

func (r *rtlsdr) Close() error {
	if r.dev != nil {
		C.rtlsdr_close(r.dev)
		r.dev = nil
	}
	return nil
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
