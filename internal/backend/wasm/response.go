package wasm

import (
	"encoding/json"

	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/fastschema/qjs"
)

// allowedHeaders are the only response headers a handler may set (BE-02:
// filter response headers). Keys are lowercased before the check.
var allowedHeaders = map[string]bool{
	"content-type":  true,
	"cache-control": true,
}

// filterHeaders lowercases keys and keeps content-type, cache-control and
// x-* headers only.
func filterHeaders(h map[string]string) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, v := range h {
		lk := lowerKey(k)
		if allowedHeaders[lk] || hasPrefixX(lk) {
			out[lk] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func lowerKey(k string) string {
	b := []byte(k)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func hasPrefixX(k string) bool {
	return len(k) > 2 && k[0] == 'x' && k[1] == '-'
}

// extractResponse validates the settled handle() result against the BE-02
// response contract: {status 100-599, headers (filtered), body JSON <=
// MaxResponseBytes}.
func extractResponse(g *guest, v *qjs.Value, maxBodyBytes int) (response *backend.Response, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = g.panicErr("response", r)
			response = nil
		}
	}()
	if v == nil || !v.IsObject() {
		return nil, httpx.Errorf(httpx.CodeInternal, "handler must return an object {status, headers, body}")
	}

	statusV := v.GetPropertyStr("status")
	defer g.freeSafe(statusV)
	if g.takeOOMSafe() {
		return nil, qjs.ErrOutOfMemory
	}
	if statusV == nil || !statusV.IsNumber() || statusV.IsNaN() || statusV.IsInfinity() {
		return nil, httpx.Errorf(httpx.CodeInternal, "handler response is missing numeric status")
	}
	sf := statusV.Float64()
	status := int(sf)
	if float64(status) != sf || status < 100 || status > 599 {
		return nil, httpx.Errorf(httpx.CodeInternal, "handler returned invalid status %v (want integer 100-599)", sf)
	}

	var headers map[string]string
	hv := v.GetPropertyStr("headers")
	defer g.freeSafe(hv)
	if g.takeOOMSafe() {
		return nil, qjs.ErrOutOfMemory
	}
	if hv != nil && hv.IsObject() {
		names, err := hv.GetOwnPropertyNames()
		if g.takeOOMSafe() {
			return nil, qjs.ErrOutOfMemory
		}
		if err == nil {
			seen := make(map[string]string, len(names))
			for _, n := range names {
				pv := hv.GetPropertyStr(n)
				if g.takeOOMSafe() {
					g.freeSafe(pv)
					return nil, qjs.ErrOutOfMemory
				}
				if pv != nil && pv.IsString() {
					seen[n] = pv.String()
					if g.takeOOMSafe() {
						g.freeSafe(pv)
						return nil, qjs.ErrOutOfMemory
					}
				}
				g.freeSafe(pv)
			}
			headers = filterHeaders(seen)
		}
	}

	body := json.RawMessage("null")
	bv := v.GetPropertyStr("body")
	defer g.freeSafe(bv)
	if g.takeOOMSafe() {
		return nil, qjs.ErrOutOfMemory
	}
	if bv != nil && !bv.IsUndefined() {
		s, err := g.stringifyJSON(bv)
		if err != nil {
			return nil, asProblem(err, httpx.Errorf(httpx.CodeInternal, "handler response body is not JSON-serializable: %s", sanitize(simpleErr(err))))
		}
		body = json.RawMessage(s)
	}
	if len(body) > maxBodyBytes {
		return nil, httpx.Errorf(httpx.CodeInternal, "handler response body %d bytes exceeds limit %d", len(body), maxBodyBytes)
	}

	return &backend.Response{Status: status, Headers: headers, Body: body}, nil
}

func simpleErr(err error) error {
	if err == nil {
		return nil
	}
	return stringsError(err.Error())
}
