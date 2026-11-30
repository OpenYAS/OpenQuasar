// Package metrics — минимальный реестр метрик в формате Prometheus text.
// Без внешних зависимостей; enough для одиночного процесса.
package metrics

import (
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

type Registry struct {
	mu        sync.Mutex
	started   time.Time
	counters  map[string]*counter
	gauges    map[string]*gauge
	observers map[string]*observer
}

type counter struct {
	value int64
	help  string
}
type gauge struct {
	fn   func() float64
	help string
}
type observer struct {
	count int64
	sum   float64
	help  string
}

func New() *Registry {
	r := &Registry{
		started:   time.Now(),
		counters:  map[string]*counter{},
		gauges:    map[string]*gauge{},
		observers: map[string]*observer{},
	}
	r.RegisterRuntimeMetrics()
	return r
}

// RegisterRuntimeMetrics регистрирует системные метрики среды выполнения (RSS, Heap, Goroutines) (OQ-A34).
func (r *Registry) RegisterRuntimeMetrics() {
	r.GaugeFn("go_goroutines", "Number of currently active goroutines", func() float64 {
		return float64(runtime.NumGoroutine())
	})
	r.GaugeFn("go_mem_heap_alloc_bytes", "Bytes of allocated heap objects", func() float64 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return float64(m.HeapAlloc)
	})
	r.GaugeFn("go_mem_heap_sys_bytes", "Bytes of heap memory obtained from OS", func() float64 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return float64(m.HeapSys)
	})
	r.GaugeFn("go_mem_rss_bytes", "Estimated resident memory in bytes", func() float64 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return float64(m.Sys - m.HeapReleased)
	})
}

// Counter регистрирует (идемпотентно) счётчик и увеличивает его на d.
// name должен уже содержать метки, например `openquasar_commands_total{status="ok"}`.
func (r *Registry) Counter(name, help string, d int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.counters[name]
	if !ok {
		c = &counter{help: help}
		r.counters[name] = c
	}
	c.value += d
}

// GaugeFn регистрирует gauge, вычисляемый при рендере.
func (r *Registry) GaugeFn(name, help string, fn func() float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gauges[name] = &gauge{fn: fn, help: help}
}

// Observe добавляет наблюдение к сводке (count+sum рендерятся отдельно).
func (r *Registry) Observe(name, help string, v float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, ok := r.observers[name]
	if !ok {
		o = &observer{help: help}
		r.observers[name] = o
	}
	o.count++
	o.sum += v
}

// Render выдаёт текст в exposition-формате Prometheus.
func (r *Registry) Render() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "# HELP openquasar_uptime_seconds Server uptime in seconds\n# TYPE openquasar_uptime_seconds gauge\nopenquasar_uptime_seconds %.3f\n", time.Since(r.started).Seconds())

	names := make([]string, 0, len(r.counters))
	for n := range r.counters {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		c := r.counters[n]
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s counter\n%s %d\n", base(n), c.help, base(n), n, c.value)
	}
	gn := make([]string, 0, len(r.gauges))
	for n := range r.gauges {
		gn = append(gn, n)
	}
	sort.Strings(gn)
	for _, n := range gn {
		g := r.gauges[n]
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n%s %.3f\n", base(n), g.help, base(n), n, g.fn())
	}
	on := make([]string, 0, len(r.observers))
	for n := range r.observers {
		on = append(on, n)
	}
	sort.Strings(on)
	for _, n := range on {
		o := r.observers[n]
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s summary\n%s_count %d\n%s_sum %.6f\n", base(n), o.help, base(n), n, o.count, n, o.sum)
	}
	return b.String()
}

// base отрезает метки для TYPE/HELP: name{labels} -> name.
func base(n string) string {
	if i := strings.IndexByte(n, '{'); i >= 0 {
		return n[:i]
	}
	return n
}
