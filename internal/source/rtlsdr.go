//go:build cgo && !nortlsdr

package source

/*
#cgo pkg-config: librtlsdr
#include <stdint.h>
#include <stdlib.h>
#include <rtl-sdr.h>

// Defined in rtlsdr_callback.go.
extern void readaisSamples(unsigned char *buf, uint32_t len, void *ctx);

// cgo cannot pass a Go function as a C callback directly, nor an integer
// as a void pointer, so both are done here.
static int readais_read_async(rtlsdr_dev_t *dev, uintptr_t handle, uint32_t buf_num, uint32_t buf_len) {
	return rtlsdr_read_async(dev, readaisSamples, (void *)handle, buf_num, buf_len);
}
*/
import "C"

import (
	"errors"
	"fmt"
	"io"
	"math"
	"runtime/cgo"
	"sync"
	"sync/atomic"
	"time"
)

// RTLSDRSupported reports whether this build can talk to RTL-SDR devices
// directly.
const RTLSDRSupported = true

const (
	// usbBlock is the size of each transfer from the device, in bytes:
	// about 20 ms of samples at the default rate. It must be a multiple
	// of 512.
	usbBlock = 1 << 16
	// usbTransfers is how many transfers librtlsdr keeps queued with the
	// operating system.
	usbTransfers = 15
	// queueBlocks is how many blocks may wait to be read: over a second's
	// worth at the default rate.
	queueBlocks = 64
)

// rtlsdr reads from a device on a thread of its own.
//
// The device holds very few samples itself. So librtlsdr keeps several
// transfers queued with the operating system and hands each block to a
// callback as it arrives; the callback only copies the block into a queue,
// from which Read takes it.
type rtlsdr struct {
	*blockQueue
	dev    *C.rtlsdr_dev_t
	handle cgo.Handle

	stopped chan struct{} // closed when the reading thread has finished
	closing atomic.Bool
	once    sync.Once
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
	r := &rtlsdr{
		blockQueue: newBlockQueue(queueBlocks),
		dev:        dev,
		stopped:    make(chan struct{}),
	}
	if err := r.configure(cfg); err != nil {
		C.rtlsdr_close(dev)
		return nil, err
	}
	r.handle = cgo.NewHandle(r)
	go r.run()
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

// run is the reading thread. rtlsdr_read_async does not return until the
// device fails or Close cancels it.
func (r *rtlsdr) run() {
	rc := C.readais_read_async(r.dev, C.uintptr_t(r.handle), usbTransfers, usbBlock)
	var err error
	switch {
	case r.closing.Load():
		// Stopped on request: the stream simply ends.
	case rc != 0:
		err = fmt.Errorf("reading from RTL-SDR failed (code %d)", int(rc))
	default:
		err = errors.New("RTL-SDR stopped sending samples; was it unplugged?")
	}
	r.finish(err)
	close(r.stopped)
}

// Close stops the device. It is safe to call while a Read is waiting,
// which then returns io.EOF.
func (r *rtlsdr) Close() error {
	r.once.Do(func() {
		r.closing.Store(true)
		// Cancelling has no effect until the reading thread has got as
		// far as starting its transfers, so keep asking until it stops.
		for stopped := false; !stopped; {
			C.rtlsdr_cancel_async(r.dev)
			select {
			case <-r.stopped:
				stopped = true
			case <-time.After(50 * time.Millisecond):
			}
		}
		C.rtlsdr_close(r.dev)
		r.handle.Delete()
	})
	return nil
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
