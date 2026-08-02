// Package metrics exposes a minimal Prometheus text-format registry without
// external dependencies.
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

// Metrics is an in-process registry of counters and gauges.
type Metrics struct {
	mu       sync.Mutex
	counters map[string]float64
	gauges   map[string]float64
}

// New creates an empty registry.
func New() *Metrics {
	return &Metrics{counters: make(map[string]float64), gauges: make(map[string]float64)}
}

// Inc increments a counter with optional key=value label pairs.
func (m *Metrics) Inc(name string, labels ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := metricKey(name, labels)
	m.counters[key]++
}

// Set replaces a gauge value.
func (m *Metrics) Set(name string, value float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gauges[name] = value
}

// ServeHTTP writes the registry in Prometheus text exposition format.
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

// TrackListener wraps a listener so accepted and active connections are
// recorded as a counter and a gauge.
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
