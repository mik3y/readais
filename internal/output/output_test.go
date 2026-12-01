package output

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// startHub serves a hub on a loopback TCP socket.
func startHub(t *testing.T) (*Hub, string) {
	t.Helper()
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	h := NewHub()
	go h.Serve(ln)
	return h, ln.Addr().String()
}

// waitClients blocks until the hub has n clients.
func waitClients(t *testing.T, h *Hub, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); h.Clients() != n; {
		if time.Now().After(deadline) {
			t.Fatalf("hub has %d clients, want %d", h.Clients(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestHubBroadcasts(t *testing.T) {
	h, addr := startHub(t)
	var readers []*bufio.Reader
	for i := 0; i < 3; i++ {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		readers = append(readers, bufio.NewReader(conn))
	}
	waitClients(t, h, 3)

	h.Publish([]byte("one\n"))
	h.Publish([]byte("two\n"))
	for i, r := range readers {
		for _, want := range []string{"one\n", "two\n"} {
			if got, err := r.ReadString('\n'); got != want {
				t.Errorf("client %d: got %q (%v), want %q", i, got, err, want)
			}
		}
	}
}

func TestHubForgetsDepartedClients(t *testing.T) {
	h, addr := startHub(t)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	waitClients(t, h, 1)
	conn.Close()
	waitClients(t, h, 0)
	h.Publish([]byte("nobody is listening\n")) // must not block or panic
}

func TestHubDropsSlowClients(t *testing.T) {
	h, addr := startHub(t)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	waitClients(t, h, 1)

	// The client never reads. Once the socket buffers and the backlog are
	// full it has to be cut loose, and Publish must not stall meanwhile.
	line := make([]byte, 64<<10)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100*clientBacklog && h.Clients() > 0; i++ {
			h.Publish(line)
		}
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Publish blocked on a slow client")
	}
	if n := h.Clients(); n != 0 {
		t.Errorf("slow client still connected (%d clients)", n)
	}
}

func TestHubCloseFlushes(t *testing.T) {
	h, addr := startHub(t)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	waitClients(t, h, 1)

	const n = 500
	for i := 0; i < n; i++ {
		h.Publish([]byte("line\n"))
	}
	h.Close()

	// Everything queued before Close arrives, then the connection ends.
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	got := 0
	for sc := bufio.NewScanner(conn); sc.Scan(); {
		got++
	}
	if got != n {
		t.Errorf("got %d lines, want %d", got, n)
	}

	// A closed hub turns newcomers away.
	late, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer late.Close()
	late.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := late.Read(make([]byte, 1)); err == nil {
		t.Error("closed hub kept a new client")
	}
}

func TestParseAddr(t *testing.T) {
	for spec, want := range map[string][2]string{
		":10110":                 {"tcp", ":10110"},
		"localhost:10110":        {"tcp", "localhost:10110"},
		"tcp://0.0.0.0:10110":    {"tcp", "0.0.0.0:10110"},
		"[::1]:10110":            {"tcp", "[::1]:10110"},
		"/run/readais.sock":      {"unix", "/run/readais.sock"},
		"./readais.sock":         {"unix", "./readais.sock"},
		"unix:///run/ais.sock":   {"unix", "/run/ais.sock"},
		"unix:relative/ais.sock": {"unix", "relative/ais.sock"},
	} {
		network, addr := parseAddr(spec)
		if network != want[0] || addr != want[1] {
			t.Errorf("%q: got %s %q, want %s %q", spec, network, addr, want[0], want[1])
		}
	}
}

func TestListenUnix(t *testing.T) {
	// Unix socket paths are limited to about 100 bytes, which rules out
	// t.TempDir on some systems.
	dir, err := os.MkdirTemp("", "readais")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "ais.sock")

	first, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	// The address is taken while something is listening on it.
	if _, err := Listen(path); err == nil {
		t.Fatal("listened twice on the same socket")
	}

	// Simulate a crash: the listener goes away but its file stays behind.
	first.(*net.UnixListener).SetUnlinkOnClose(false)
	first.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("socket file should have been left behind: %v", err)
	}
	second, err := Listen(path)
	if err != nil {
		t.Fatalf("stale socket was not replaced: %v", err)
	}
	second.Close()

	// Anything that is not a socket is never deleted.
	file := filepath.Join(dir, "precious")
	os.WriteFile(file, []byte("data"), 0o600)
	if _, err := Listen(file); err == nil {
		t.Error("listened on top of a regular file")
	}
	if _, err := os.Stat(file); err != nil {
		t.Error("regular file was removed")
	}
}
