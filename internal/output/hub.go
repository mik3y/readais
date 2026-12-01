// Package output delivers decoded messages to the programs consuming them.
package output

import (
	"net"
	"sync"
	"time"
)

const (
	// clientBacklog is how many lines may wait for one client. AIS tops out
	// at 4500 messages a minute over both channels, so this is several
	// seconds of the busiest possible traffic.
	clientBacklog = 1024
	// writeTimeout bounds a single write to a client.
	writeTimeout = 10 * time.Second
)

// Hub fans lines out to any number of connected clients.
//
// A client that cannot keep up is disconnected rather than allowed to slow
// the receiver down or to silently miss messages: it can tell that it was
// dropped, and reconnect.
type Hub struct {
	mu      sync.Mutex
	clients map[*client]struct{}
	closed  bool
	wg      sync.WaitGroup
}

type client struct {
	conn  net.Conn
	lines chan []byte
}

// NewHub returns a hub with no clients.
func NewHub() *Hub {
	return &Hub{clients: map[*client]struct{}{}}
}

// Serve accepts clients from ln until it is closed, and returns the error
// that ended the accept loop.
func (h *Hub) Serve(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		h.add(conn)
	}
}

func (h *Hub) add(conn net.Conn) {
	c := &client{conn: conn, lines: make(chan []byte, clientBacklog)}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		conn.Close()
		return
	}
	h.clients[c] = struct{}{}
	h.wg.Add(1)
	h.mu.Unlock()

	// Writer: drains the queue, then hangs up.
	go func() {
		defer h.wg.Done()
		defer conn.Close()
		for line := range c.lines {
			conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if _, err := conn.Write(line); err != nil {
				h.remove(c)
				// Keep draining so that Publish and Close never block.
				for range c.lines {
				}
				return
			}
		}
	}()
	// Reader: clients have nothing to say, but reading is how a hang-up
	// is noticed while the channel is quiet.
	go func() {
		var buf [256]byte
		for {
			if _, err := conn.Read(buf[:]); err != nil {
				h.remove(c)
				return
			}
		}
	}()
}

// remove forgets a client and lets its writer finish.
func (h *Hub) remove(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		close(c.lines)
	}
}

// Publish queues line for every client. It never blocks. The caller must
// not modify line afterwards.
func (h *Hub) Publish(line []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c.lines <- line:
		default:
			// Too far behind. Closing the connection also stops the
			// writer if it is stuck in a write.
			delete(h.clients, c)
			close(c.lines)
			c.conn.Close()
		}
	}
}

// Clients returns the number of connected clients.
func (h *Hub) Clients() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// Close sends what is already queued, disconnects every client and refuses
// new ones. Listeners passed to Serve are not closed.
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	for c := range h.clients {
		delete(h.clients, c)
		close(c.lines)
	}
	h.mu.Unlock()
	h.wg.Wait()
}
