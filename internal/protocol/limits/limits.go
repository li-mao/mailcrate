// Package limits 限制并发接受的协议连接数。每个应用实例各自执行上限，
// 因此总容量随实例数量水平扩展。
package limits

import (
	"net"
	"sync"
)

// Listener 最多接受 max 个并发连接。达到上限时，新接受的连接交给 reject
// 并立即关闭，而不是返回给调用方。
type Listener struct {
	net.Listener
	sem    chan struct{}
	reject func(net.Conn)
}

// NewListener 用连接上限包装 listener。max 小于等于零时禁用上限并原样
// 返回 listener。reject 可以为 nil。
func NewListener(listener net.Listener, max int, reject func(net.Conn)) net.Listener {
	if listener == nil || max <= 0 {
		return listener
	}
	if reject == nil {
		reject = func(net.Conn) {}
	}
	return &Listener{Listener: listener, sem: make(chan struct{}, max), reject: reject}
}

// Accept 在有空闲槽位时返回下一个连接。上限已满时，连接被拒绝并关闭，
// Accept 继续等待下一个连接。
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
