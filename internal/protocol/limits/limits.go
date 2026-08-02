// Package limits caps the number of concurrently accepted protocol
// connections. Every application instance enforces its own cap, so total
// capacity scales horizontally with the number of instances.
package limits

import (
	"net"
	"sync"
)

// Listener accepts at most max concurrent connections. When the cap is
// reached, newly accepted connections are handed to reject and closed
// immediately instead of being returned.
type Listener struct {
	net.Listener
	sem    chan struct{}
	reject func(net.Conn)
}

// NewListener wraps listener with a connection cap. A max of zero or less
// disables the cap and returns listener unchanged. reject may be nil.
func NewListener(listener net.Listener, max int, reject func(net.Conn)) net.Listener {
	if listener == nil || max <= 0 {
		return listener
	}
	if reject == nil {
		reject = func(net.Conn) {}
	}
	return &Listener{Listener: listener, sem: make(chan struct{}, max), reject: reject}
}

// Accept returns the next connection when a slot is free. When the cap is
// full, the connection is rejected and closed and Accept keeps waiting for
// the next one.
func (l *Listener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.sem <- struct{}{}:
			return &tracked{Conn: conn, release: func() { <-l.sem }}, nil
		default:
			l.reject(conn)
			_ = conn.Close()
		}
	}
}

type tracked struct {
	net.Conn
	once    sync.Once
	release func()
}

func (t *tracked) Close() error {
	err := t.Conn.Close()
	t.once.Do(t.release)
	return err
}
