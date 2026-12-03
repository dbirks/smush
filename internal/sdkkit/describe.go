package sdkkit

import (
	"strings"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/permissions"
)

var validTargets = map[string]bool{
	"watchos": true,
	"ios":     true,
	"android": true,
	"preview": true,
}

// DescribeOptions filters the embedded capability catalog.
type DescribeOptions struct {
	Method string
	Target string
}

// DescribeResult holds either one detailed method or a filtered catalog list.
type DescribeResult struct {
	Method       *permissions.Method
	Capabilities []map[string]any
	Target       string
}

// Describe loads the embedded capability registry and returns either a single
// capability method or the filtered catalog.
func Describe(opts DescribeOptions) (*DescribeResult, error) {
	if opts.Target != "" && !validTargets[opts.Target] {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument,
			"unknown target %q (expected watchos, ios, android, or preview)", opts.Target)
	}
	reg, err := permissions.LoadEmbedded()
	if err != nil {
		return nil, err
	}

	if opts.Method == "" {
		return &DescribeResult{
			Capabilities: reg.Catalog(opts.Target),
			Target:       opts.Target,
		}, nil
	}

	if strings.Contains(opts.Method, ".") {
		for _, m := range reg.All() {
			if m.ID != opts.Method {
				continue
			}
			if opts.Target != "" && !supportsTarget(m, opts.Target) {
				return nil, httpx.Errorf(httpx.CodeNotFound,
					"capability %q does not support target %q", opts.Method, opts.Target)
			}
			mm := m
			return &DescribeResult{Method: &mm, Target: opts.Target}, nil
		}
		return nil, httpx.Errorf(httpx.CodeNotFound, "unknown capability %q", opts.Method)
	}

	prefix := opts.Method + "."
	var filtered []map[string]any
	for _, entry := range reg.Catalog(opts.Target) {
		if id, _ := entry["id"].(string); strings.HasPrefix(id, prefix) {
			filtered = append(filtered, entry)
		}
	}
	if len(filtered) == 0 {
		if opts.Target != "" {
			return nil, httpx.Errorf(httpx.CodeNotFound,
				"no capabilities in namespace %q support target %q", opts.Method, opts.Target)
		}
		return nil, httpx.Errorf(httpx.CodeNotFound, "unknown capability or namespace %q", opts.Method)
	}
	return &DescribeResult{
		Capabilities: filtered,
		Target:       opts.Target,
	}, nil
}

func supportsTarget(m permissions.Method, target string) bool {
	for _, t := range m.Targets {
		if t == target {
			return true
		}
	}
	return false
}
