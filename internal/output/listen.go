package output

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
)

// Listen opens the socket described by spec, which takes one of the forms
//
//	tcp://host:port   host:port   :port     a TCP socket
//	unix:///some/path /some/path  ./path    a Unix domain socket
func Listen(spec string) (net.Listener, error) {
	network, addr := parseAddr(spec)
	if addr == "" {
		return nil, fmt.Errorf("empty listen address %q", spec)
	}
	if network == "unix" {
		if err := removeStaleSocket(addr); err != nil {
			return nil, err
		}
	}
	return net.Listen(network, addr)
}

func parseAddr(spec string) (network, addr string) {
	switch {
	case strings.HasPrefix(spec, "tcp://"):
		return "tcp", strings.TrimPrefix(spec, "tcp://")
	case strings.HasPrefix(spec, "unix://"):
		return "unix", strings.TrimPrefix(spec, "unix://")
	case strings.HasPrefix(spec, "unix:"):
		return "unix", strings.TrimPrefix(spec, "unix:")
	case strings.Contains(spec, "/"):
		return "unix", spec
	}
	return "tcp", spec
}

// removeStaleSocket deletes a socket file left behind by a process that is
// no longer running, which would otherwise make the address unusable. A
// socket something is still listening on, or a file that is not a socket,
// is left alone and reported.
func removeStaleSocket(path string) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		conn.Close()
		return fmt.Errorf("%s is in use by another process", path)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("%s exists and could not be checked: %w", path, err)
	}
	return os.Remove(path)
}
