package obs

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/dbirks/smush/internal/httpx"
)

type metric struct {
	kind    string
	labels  []string
	values  map[string]float64
	buckets []float64
	hist    map[string][]float64
}
type Registry struct {
	mu      sync.Mutex
	metrics map[string]*metric
}

func NewRegistry() *Registry {
	r := &Registry{metrics: map[string]*metric{}}
	r.Register("smush_http_requests_total", "counter", []string{"route", "code"})
	r.Register("smush_http_request_duration_seconds", "histogram", nil)
	r.Register("smush_jobs_queue_depth", "gauge", nil)
	r.Register("smush_job_outcomes_total", "counter", []string{"status"})
	r.Register("smush_build_duration_seconds", "histogram", nil)
	r.Register("smush_device_sync_age_seconds", "gauge", nil)
	r.Register("smush_runtime_exceptions_total", "counter", nil)
	r.Register("smush_rollbacks_total", "counter", nil)
	return r
}

var Default = NewRegistry()

func (r *Registry) Register(name, kind string, labels []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.metrics[name] = &metric{kind: kind, labels: append([]string(nil), labels...), values: map[string]float64{}, buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}, hist: map[string][]float64{}}
}
func key(labels []string) string { return strings.Join(labels, "\x00") }
func (r *Registry) Add(name string, value float64, labels ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.metrics[name]
	if m == nil || len(labels) != len(m.labels) || m.kind == "histogram" || m.kind == "counter" && value < 0 {
		return
	}
	m.values[key(labels)] += value
}
func (r *Registry) Set(name string, value float64, labels ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.metrics[name]
	if m == nil || m.kind != "gauge" || len(labels) != len(m.labels) {
		return
	}
	m.values[key(labels)] = value
}
func (r *Registry) Observe(name string, value float64, labels ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.metrics[name]
	if m == nil || m.kind != "histogram" || len(labels) != len(m.labels) {
		return
	}
	k := key(labels)
	h := m.hist[k]
	if h == nil {
		h = make([]float64, len(m.buckets)+2)
	}
	for i, b := range m.buckets {
		if value <= b {
			h[i]++
		}
	}
	h[len(m.buckets)]++
	h[len(m.buckets)+1] += value
	m.hist[k] = h
}
func labelsText(names []string, k string, extra string) string {
	parts := []string{}
	values := strings.Split(k, "\x00")
	for i, n := range names {
		parts = append(parts, n+"="+strconv.Quote(values[i]))
	}
	if extra != "" {
		parts = append(parts, extra)
	}
	if len(parts) == 0 {
		return ""
	}
	return "{" + strings.Join(parts, ",") + "}"
}
func (r *Registry) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	names := make([]string, 0, len(r.metrics))
	for n := range r.metrics {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		m := r.metrics[n]
		fmt.Fprintf(w, "# TYPE %s %s\n", n, m.kind)
		if m.kind == "histogram" {
			keys := make([]string, 0, len(m.hist))
			for k := range m.hist {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				h := m.hist[k]
				for i, b := range m.buckets {
					fmt.Fprintf(w, "%s_bucket%s %g\n", n, labelsText(m.labels, k, `le="`+strconv.FormatFloat(b, 'g', -1, 64)+`"`), h[i])
				}
				fmt.Fprintf(w, "%s_bucket%s %g\n%s_sum%s %g\n%s_count%s %g\n", n, labelsText(m.labels, k, `le="+Inf"`), h[len(m.buckets)], n, labelsText(m.labels, k, ""), h[len(m.buckets)+1], n, labelsText(m.labels, k, ""), h[len(m.buckets)])
			}
			continue
		}
		keys := make([]string, 0, len(m.values))
		for k := range m.values {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(w, "%s%s %g\n", n, labelsText(m.labels, k, ""), m.values[k])
		}
	}
}
func Routes(d *httpx.Deps) []httpx.Route {
	return append([]httpx.Route{{Method: "GET", Pattern: "/metrics", Root: true, Auth: httpx.AuthAdmin, Scope: "admin", Handler: func(w http.ResponseWriter, r *http.Request) error { Default.ServeHTTP(w, r); return nil }}}, logRoutes(d)...)
}
