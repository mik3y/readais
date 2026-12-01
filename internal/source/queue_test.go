package source

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"
)

func TestBlockQueueOrder(t *testing.T) {
	q := newBlockQueue(4)
	q.deliver([]byte("hello "))
	q.deliver([]byte("world"))
	q.finish(nil)
	// Read in pieces smaller than a block.
	var got []byte
	buf := make([]byte, 4)
	for {
		n, err := q.Read(buf)
		got = append(got, buf[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if string(got) != "hello world" {
		t.Errorf("got %q", got)
	}
	if q.Dropped() != 0 {
		t.Errorf("dropped %d bytes of a stream that fitted", q.Dropped())
	}
}

func TestBlockQueueDropsWhenFull(t *testing.T) {
	q := newBlockQueue(3)
	// Nobody is reading. The first three blocks are kept; the rest are
	// counted and discarded, and deliver never waits.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := byte(0); i < 10; i++ {
			q.deliver(bytes.Repeat([]byte{i}, 100))
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deliver blocked on a full queue")
	}
	if q.Dropped() != 700 {
		t.Errorf("dropped %d bytes, want 700", q.Dropped())
	}
	// Reading makes room again, and what was kept is intact and in order.
	buf := make([]byte, 100)
	for want := byte(0); want < 3; want++ {
		if n, err := q.Read(buf); n != 100 || err != nil || buf[0] != want || buf[99] != want {
			t.Fatalf("block %d: read %d bytes starting %d (%v)", want, n, buf[0], err)
		}
	}
	q.deliver(bytes.Repeat([]byte{42}, 100))
	if n, _ := q.Read(buf); n != 100 || buf[0] != 42 {
		t.Errorf("after making room: read %d bytes starting %d", n, buf[0])
	}
	if q.Dropped() != 700 {
		t.Errorf("dropped count moved to %d", q.Dropped())
	}
}

func TestBlockQueueReportsFailure(t *testing.T) {
	q := newBlockQueue(2)
	q.deliver([]byte("last words"))
	unplugged := errors.New("unplugged")
	q.finish(unplugged)
	// What arrived before the failure is still delivered.
	buf := make([]byte, 64)
	if n, err := q.Read(buf); string(buf[:n]) != "last words" || err != nil {
		t.Errorf("got %q, %v", buf[:n], err)
	}
	if _, err := q.Read(buf); err != unplugged {
		t.Errorf("got %v, want the failure", err)
	}
}

func TestBlockQueueReadWaits(t *testing.T) {
	q := newBlockQueue(2)
	go func() {
		time.Sleep(20 * time.Millisecond)
		q.deliver([]byte("late"))
	}()
	buf := make([]byte, 8)
	if n, err := q.Read(buf); string(buf[:n]) != "late" || err != nil {
		t.Errorf("got %q, %v", buf[:n], err)
	}
}

func TestBlockQueueReusesBlocks(t *testing.T) {
	q := newBlockQueue(2)
	buf := make([]byte, 1000)
	block := bytes.Repeat([]byte{7}, 1000)
	allocs := testing.AllocsPerRun(100, func() {
		q.deliver(block)
		q.Read(buf)
	})
	// Steady state should hand the same blocks back and forth.
	if allocs > 0.1 {
		t.Errorf("%.1f allocations per block", allocs)
	}
}
