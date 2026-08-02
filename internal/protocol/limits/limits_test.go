package limits

import (
	"io"
	"net"
	"testing"
	"time"
)

func TestListenerRejectsConnectionAtCapacityAndReleasesOnClose(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })

	rejected := make(chan net.Conn, 2)
	accepted := make(chan net.Conn, 2)
	listener := NewListener(raw, 1, func(conn net.Conn) { rejected <- conn })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted <- conn
		}
	}()

	first, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	firstConn := <-accepted

	second, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	<-rejected
	buffer := make([]byte, 1)
	if _, err := second.Read(buffer); err != io.EOF {
		t.Fatalf("over-capacity connection read = %v, want EOF", err)
	}

	firstConn.Close()
	third, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer third.Close()
	thirdConn := <-accepted
	thirdConn.Close()
}

func TestListenerUnlimitedWhenMaxIsZero(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()

	if got := NewListener(raw, 0, nil); got != raw {
		t.Fatal("max 0 must return the raw listener unchanged")
	}
}

func TestListenerAcceptsConcurrentConnectionsUpToCap(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })

	accepted := make(chan net.Conn, 4)
	listener := NewListener(raw, 2, func(net.Conn) { t.Error("unexpected rejection under cap") })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted <- conn
		}
	}()

	first, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	select {
	case conn := <-accepted:
		conn.Close()
	case <-time.After(time.Second):
		t.Fatal("first connection not accepted")
	}
	select {
	case conn := <-accepted:
		conn.Close()
	case <-time.After(time.Second):
		t.Fatal("second connection not accepted")
	}
}
