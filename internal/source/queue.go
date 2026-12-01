package source

import (
	"io"
	"sync/atomic"
)

// blockQueue carries blocks of samples from a device's reading thread to
// whoever calls Read, without ever making the reading thread wait.
//
// A radio produces samples whether or not anyone is ready for them. If the
// reader stalls, on a slow terminal or a full pipe, the queue takes up the
// slack; if it fills, whole blocks are dropped and counted, so that the
// loss is known about and the reading thread keeps its place in the stream.
type blockQueue struct {
	blocks  chan []byte // filled blocks, from deliver to Read
	spare   chan []byte // used blocks, from Read back to deliver
	current []byte      // the unread part of the block Read is working through
	whole   []byte      // that block from its start, for returning to spare

	dropped atomic.Uint64
	err     error // set before blocks is closed
}

func newBlockQueue(capacity int) *blockQueue {
	return &blockQueue{
		blocks: make(chan []byte, capacity),
		spare:  make(chan []byte, capacity+2),
	}
}

// deliver queues a copy of samples. It never blocks. It is called from the
// reading thread only.
func (q *blockQueue) deliver(samples []byte) {
	var block []byte
	select {
	case block = <-q.spare:
	default:
	}
	block = append(block[:0], samples...)
	select {
	case q.blocks <- block:
	default:
		q.dropped.Add(uint64(len(samples)))
		select {
		case q.spare <- block:
		default:
		}
	}
}

// finish ends the stream: once the queued blocks have been read, Read
// returns err, or io.EOF if err is nil. It is called from the reading
// thread, after its last deliver.
func (q *blockQueue) finish(err error) {
	q.err = err
	close(q.blocks)
}

// Read returns samples in the order they were delivered, waiting if there
// are none yet.
func (q *blockQueue) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(q.current) == 0 {
		if q.whole != nil {
			select {
			case q.spare <- q.whole:
			default:
			}
			q.whole = nil
		}
		block, ok := <-q.blocks
		if !ok {
			if q.err != nil {
				return 0, q.err
			}
			return 0, io.EOF
		}
		q.whole, q.current = block, block
	}
	n := copy(p, q.current)
	q.current = q.current[n:]
	return n, nil
}

// Dropped returns the number of bytes of samples discarded because Read
// was not called often enough to keep up.
func (q *blockQueue) Dropped() uint64 { return q.dropped.Load() }

// Dropper is implemented by sources that can lose samples when they are not
// read fast enough, and count what they lose.
type Dropper interface {
	Dropped() uint64
}
