// Package metrics 提供无外部依赖的最小 Prometheus 文本格式注册表。
package metrics

import (
	"fmt"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Metrics 是进程内计数器与仪表注册表。
type Metrics struct {
	mu       sync.Mutex
	counters map[string]float64
	gauges   map[string]float64
}

// New 创建空注册表。
func New() *Metrics {
	return &Metrics{counters: make(map[string]float64), gauges: make(map[string]float64)}
}

// Inc 递增计数器，可携带 key=value 标签对。
func (m *Metrics) Inc(name string, labels ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := metricKey(name, labels)
	m.counters[key]++
}

// Set 替换仪表值。
func (m *Metrics) Set(name string, value float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gauges[name] = value
}

// ServeHTTP 以 Prometheus 文本暴露格式写出注册表。
func (m *Metrics) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		response.Header().Set("Allow", "GET")
		http.Error(response, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	response.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	response.WriteHeader(http.StatusOK)
	for family, entries := range m.expositionLocked() {
		fmt.Fprintf(response, "# TYPE %s %s\n", family, entryType(entries[0].kind))
		for _, entry := range entries {
			fmt.Fprintf(response, "%s %s\n", entry.name, strconv.FormatFloat(entry.value, 'g', -1, 64))
		}
	}
}

type metricEntry struct {
	name  string
	value float64
	kind  string
}

func (m *Metrics) expositionLocked() map[string][]metricEntry {
	families := make(map[string][]metricEntry)
	for name, value := range m.counters {
		family := strings.SplitN(name, "{", 2)[0]
		families[family] = append(families[family], metricEntry{name: name, value: value, kind: "counter"})
	}
	for name, value := range m.gauges {
		families[name] = append(families[name], metricEntry{name: name, value: value, kind: "gauge"})
	}
	for family := range families {
		sort.Slice(families[family], func(i, j int) bool { return families[family][i].name < families[family][j].name })
	}
	return families
}

func entryType(kind string) string {
	if kind == "gauge" {
		return "gauge"
	}
	return "counter"
}

func metricKey(name string, labels []string) string {
	if len(labels) == 0 {
		return name
	}
	pairs := make([]string, 0, len(labels)/2)
	for index := 0; index+1 < len(labels); index += 2 {
		pairs = append(pairs, fmt.Sprintf("%s=%q", labels[index], labels[index+1]))
	}
	return name + "{" + strings.Join(pairs, ",") + "}"
}

// TrackListener 包装监听器，把已接受连接与活跃连接分别记录为计数器与
// 仪表。
func (m *Metrics) TrackListener(listener net.Listener, totalName, activeName string) net.Listener {
	return &trackedListener{Listener: listener, metrics: m, total: totalName, active: activeName}
}

type trackedListener struct {
	net.Listener
	metrics *Metrics
	total   string
	active  string
	count   atomic.Int64
}

func (l *trackedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.metrics.Inc(l.total)
	count := l.count.Add(1)
	l.metrics.Set(l.active, float64(count))
	return &trackedConn{Conn: conn, listener: l}, nil
}

type trackedConn struct {
	net.Conn
	listener *trackedListener
	once     sync.Once
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		count := c.listener.count.Add(-1)
		c.listener.metrics.Set(c.listener.active, float64(count))
	})
	return err
}
