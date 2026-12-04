package oci

// New must default and clamp backend.Limits field by field: a caller that sets
// only some of the fields keeps exactly those values and only the unset or
// over-max ones fall back to the BE-02 defaults. A whole-struct replacement
// would silently discard caller limits such as MaxRequestBytes.
//
// Each case lists the input and `keep`: the subset of input fields expected to
// survive; every other field must come back as the BE-02 default.

import (
	"testing"
	"time"

	"github.com/dbirks/smush/internal/backend"
)

// defaultsWith returns DefaultLimits with each non-zero field of set applied
// on top.
func defaultsWith(set backend.Limits) backend.Limits {
	out := backend.DefaultLimits()
	if set.MemoryBytes != 0 {
		out.MemoryBytes = set.MemoryBytes
	}
	if set.CPUTime != 0 {
		out.CPUTime = set.CPUTime
	}
	if set.WallTime != 0 {
		out.WallTime = set.WallTime
	}
	if set.MaxRequestBytes != 0 {
		out.MaxRequestBytes = set.MaxRequestBytes
	}
	if set.MaxResponseBytes != 0 {
		out.MaxResponseBytes = set.MaxResponseBytes
	}
	if set.MaxConcurrent != 0 {
		out.MaxConcurrent = set.MaxConcurrent
	}
	return out
}

func TestNewLimitsDefaultedPerField(t *testing.T) {
	const (
		memory     = int64(8 << 20)
		cpu        = time.Second
		wall       = 2 * time.Second
		request    = 1024
		response   = 2048
		concurrent = 2
	)
	oversized := backend.Limits{
		MemoryBytes:      64 << 20,
		CPUTime:          time.Minute,
		WallTime:         time.Minute,
		MaxRequestBytes:  1 << 24,
		MaxResponseBytes: 1 << 24,
		MaxConcurrent:    64,
	}
	valid := backend.Limits{
		MemoryBytes:      memory,
		CPUTime:          cpu,
		WallTime:         wall,
		MaxRequestBytes:  request,
		MaxResponseBytes: response,
		MaxConcurrent:    concurrent,
	}
	cases := []struct {
		name string
		in   backend.Limits
		keep backend.Limits // zero-valued fields must come back as defaults
	}{
		// Each single field set alone survives.
		{name: "memory only", in: backend.Limits{MemoryBytes: memory}, keep: backend.Limits{MemoryBytes: memory}},
		{name: "cpu time only", in: backend.Limits{CPUTime: cpu}, keep: backend.Limits{CPUTime: cpu}},
		{name: "wall time only", in: backend.Limits{WallTime: wall}, keep: backend.Limits{WallTime: wall}},
		{name: "request bytes only", in: backend.Limits{MaxRequestBytes: request}, keep: backend.Limits{MaxRequestBytes: request}},
		{name: "response bytes only", in: backend.Limits{MaxResponseBytes: response}, keep: backend.Limits{MaxResponseBytes: response}},
		{name: "concurrency only", in: backend.Limits{MaxConcurrent: concurrent}, keep: backend.Limits{MaxConcurrent: concurrent}},
		{name: "request and response only", in: backend.Limits{MaxRequestBytes: request, MaxResponseBytes: response}, keep: backend.Limits{MaxRequestBytes: request, MaxResponseBytes: response}},
		{name: "all fields valid", in: valid, keep: valid},
		// Zero values default.
		{name: "all zero", in: backend.Limits{}},
		{name: "negative memory keeps others", in: backend.Limits{MemoryBytes: -1, MaxRequestBytes: request, MaxConcurrent: concurrent}, keep: backend.Limits{MaxRequestBytes: request, MaxConcurrent: concurrent}},
		// Over-max values clamp, field by field.
		{name: "memory over max", in: backend.Limits{MemoryBytes: oversized.MemoryBytes, MaxRequestBytes: request}, keep: backend.Limits{MaxRequestBytes: request}},
		{name: "cpu time over max", in: backend.Limits{CPUTime: oversized.CPUTime, MaxRequestBytes: request}, keep: backend.Limits{MaxRequestBytes: request}},
		{name: "wall time over max", in: backend.Limits{WallTime: oversized.WallTime, MaxRequestBytes: request}, keep: backend.Limits{MaxRequestBytes: request}},
		{name: "request bytes over max", in: backend.Limits{MaxRequestBytes: oversized.MaxRequestBytes, WallTime: wall}, keep: backend.Limits{WallTime: wall}},
		{name: "response bytes over max", in: backend.Limits{MaxResponseBytes: oversized.MaxResponseBytes, WallTime: wall}, keep: backend.Limits{WallTime: wall}},
		{name: "concurrency over max", in: backend.Limits{MaxConcurrent: oversized.MaxConcurrent, WallTime: wall}, keep: backend.Limits{WallTime: wall}},
		{name: "all over max", in: oversized},
	}
	def := backend.DefaultLimits()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := defaultsWith(tc.keep)
			d := New(Config{Binary: "no-such-podman", Limits: tc.in})
			if d.cfg.Limits != want {
				t.Errorf("New().Limits = %+v, want %+v", d.cfg.Limits, want)
			}
			if d.cfg.Limits.MaxConcurrent <= 0 || d.cfg.Limits.MaxConcurrent > def.MaxConcurrent {
				t.Errorf("MaxConcurrent %d outside (0, %d]", d.cfg.Limits.MaxConcurrent, def.MaxConcurrent)
			}
			if got := cap(d.slots); got != d.cfg.Limits.MaxConcurrent {
				t.Errorf("slot pool capacity = %d, want %d", got, d.cfg.Limits.MaxConcurrent)
			}
		})
	}
}
