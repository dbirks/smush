package permissions

import (
	"encoding/json"
	"fmt"
	"github.com/dbirks/smush/internal/httpx"
	"sort"
	"strings"
)

type Method struct {
	ID          string         `json:"id"`
	Version     int            `json:"version"`
	Grant       *string        `json:"grant"`
	Targets     []string       `json:"targets"`
	Location    string         `json:"location"`
	Interaction string         `json:"interaction"`
	Offline     string         `json:"offline"`
	TimeoutMs   int            `json:"timeoutMs"`
	Errors      []string       `json:"errors"`
	Sensitive   bool           `json:"sensitive"`
	Idempotent  bool           `json:"idempotent"`
	Consent     string         `json:"consent,omitempty"`
	Limits      map[string]any `json:"limits,omitempty"`
	Description string         `json:"description"`
}
type Registry struct {
	byID map[string]Method
	full map[string]json.RawMessage
}

func LoadEmbedded() (*Registry, error) {
	r := &Registry{byID: map[string]Method{}, full: map[string]json.RawMessage{}}
	entries, err := capabilityFiles.ReadDir("capabilities")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || e.Name() == "catalog.json" {
			continue
		}
		b, err := capabilityFiles.ReadFile("capabilities/" + e.Name())
		if err != nil {
			return nil, err
		}
		var ns struct {
			Namespace string            `json:"namespace"`
			Methods   []json.RawMessage `json:"methods"`
		}
		if err = json.Unmarshal(b, &ns); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if ns.Namespace == "" || len(ns.Methods) == 0 {
			return nil, fmt.Errorf("invalid namespace %s", e.Name())
		}
		for _, raw := range ns.Methods {
			var m Method
			if err = json.Unmarshal(raw, &m); err != nil {
				return nil, err
			}
			if !strings.HasPrefix(m.ID, ns.Namespace+".") || m.Version < 1 || len(m.Targets) == 0 || m.Location == "" || m.Interaction == "" || m.Offline == "" || m.TimeoutMs <= 0 || (m.Grant != nil && *m.Grant == "") {
				return nil, fmt.Errorf("invalid capability %q", m.ID)
			}
			if _, ok := r.byID[m.ID]; ok {
				return nil, fmt.Errorf("duplicate capability %s", m.ID)
			}
			r.byID[m.ID] = m
			r.full[m.ID] = raw
		}
	}
	return r, nil
}
func (r *Registry) Get(id string, version int) (Method, error) {
	m, ok := r.byID[id]
	if !ok {
		return Method{}, httpx.Errorf(httpx.CodeUnavailable, "unknown capability")
	}
	if version < 1 || version > m.Version {
		return Method{}, httpx.Errorf(httpx.CodeIncompatible, "incompatible capability version")
	}
	return m, nil
}
func (r *Registry) All() []Method {
	out := make([]Method, 0, len(r.byID))
	for _, m := range r.byID {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
func supports(m Method, target string) bool {
	if target == "" {
		return true
	}
	for _, t := range m.Targets {
		if t == target {
			return true
		}
	}
	return false
}
func (r *Registry) Catalog(target string) []map[string]any {
	out := []map[string]any{}
	for _, m := range r.All() {
		if supports(m, target) {
			out = append(out, map[string]any{"id": m.ID, "version": m.Version, "grant": m.Grant, "targets": m.Targets, "location": m.Location, "interaction": m.Interaction, "offline": m.Offline, "sensitive": m.Sensitive, "description": m.Description})
		}
	}
	return out
}
