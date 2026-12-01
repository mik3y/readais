package demod

import (
	"math"
	"math/rand"
	"testing"

	"github.com/mik3y/readais/internal/aistest"
)

var position = aistest.Dearmor("177KQJ5000G?tO`K>RA1wUbN0TKH", 0)

// estimates runs a baseband signal through the estimator.
func estimates(sig *aistest.Signal) []float64 {
	var got []float64
	e := newFreqEstimator()
	e.onEstimate = func(hz float64) { got = append(got, hz) }
	e.process(sig.Samples)
	return got
}

func TestFreqEstimator(t *testing.T) {
	// One burst, at various distances from where it should be. No part of
	// this needs the burst to be decodable, only present.
	for _, offset := range []float64{0, 162, -1000, 3300, -7000, 7500} {
		sig := aistest.NewSignal(AudioRate, AudioRate/10)
		sig.Add(aistest.Burst{Data: position, Start: 1500, Offset: offset, Amplitude: 0.2})
		sig.AddNoise(0.02, rand.New(rand.NewSource(1)))
		got := estimates(sig)
		if len(got) == 0 {
			t.Errorf("offset %v Hz: burst not noticed", offset)
		}
		for _, hz := range got {
			if math.Abs(hz-offset) > 60 {
				t.Errorf("offset %v Hz: estimated %.0f", offset, hz)
			}
		}
	}
}

func TestFreqEstimatorIgnoresNoise(t *testing.T) {
	sig := aistest.NewSignal(AudioRate, AudioRate*20)
	sig.AddNoise(0.2, rand.New(rand.NewSource(2)))
	if got := estimates(sig); len(got) != 0 {
		t.Errorf("found %d signals in 20 s of noise: %v", len(got), got)
	}
}

func TestTunerTracker(t *testing.T) {
	var tr tunerTracker
	// One or two sightings are not enough to act on.
	tr.add(3000)
	tr.add(3040)
	if tr.locked {
		t.Fatal("locked after two estimates")
	}
	tr.add(2960)
	if !tr.locked || math.Abs(tr.offset-3000) > 1 {
		t.Fatalf("after three agreeing estimates: locked %v, offset %v", tr.locked, tr.offset)
	}

	// A stray estimate changes nothing, nor does one that is out of range.
	tr.add(-6000)
	tr.add(50000)
	if math.Abs(tr.offset-3000) > 1 {
		t.Errorf("an outlier moved the offset to %v", tr.offset)
	}
	// Small disagreements are not chased.
	tr.add(3030)
	if math.Abs(tr.offset-3000) > 1 {
		t.Errorf("offset moved to %v for a change inside the deadband", tr.offset)
	}

	// The tuner warming up shows as the estimates moving together, and is
	// followed once the new value has a majority.
	for i := 0; i < afcMemory; i++ {
		tr.add(4200)
	}
	if math.Abs(tr.offset-4200) > 1 {
		t.Errorf("did not follow the drift: offset %v", tr.offset)
	}

	// Estimates that never agree never lock.
	var scattered tunerTracker
	for _, hz := range []float64{-7000, 2000, 5500, -3000, 800, 7000, -5000, 4000, -1500} {
		scattered.add(hz)
	}
	if scattered.locked {
		t.Errorf("locked onto scattered estimates at %v", scattered.offset)
	}
}
