package oci

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/httpx"
)

func (d *Driver) Health(ctx context.Context, id string, gen int64) error {
	if err := d.available(ctx); err != nil {
		return err
	}
	if err := validateID(id, gen); err != nil {
		return err
	}
	addr, err := d.endpoint(id, gen)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, d.cfg.Limits.WallTime)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/health", nil)
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return httpx.Errorf(httpx.CodeUnavailable, "OCI health check failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return httpx.Errorf(httpx.CodeUnavailable, "OCI health check returned %d", resp.StatusCode)
	}
	return nil
}
func (d *Driver) Invoke(ctx context.Context, bctx backend.Context, req backend.Request) (*backend.Response, error) {
	select {
	case d.slots <- struct{}{}:
		defer func() { <-d.slots }()
	case <-ctx.Done():
		return nil, httpx.Errorf(httpx.CodeTimeout, "OCI request cancelled")
	}
	if err := d.available(ctx); err != nil {
		return nil, err
	}
	if err := validateID(bctx.AppID, bctx.Generation); err != nil {
		return nil, err
	}
	addr, err := d.endpoint(bctx.AppID, bctx.Generation)
	if err != nil {
		return nil, err
	}
	if len(req.Body) > d.cfg.Limits.MaxRequestBytes {
		return nil, httpx.Errorf(httpx.CodeQuota, "request exceeds size limit")
	}
	if len(req.Body) > 0 && !json.Valid(req.Body) {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "request body must be JSON")
	}
	u, err := url.ParseRequestURI(req.Path)
	if err != nil || !strings.HasPrefix(req.Path, "/") || strings.HasPrefix(req.Path, "//") || u.IsAbs() {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid request path")
	}
	ctx, cancel := context.WithTimeout(ctx, d.cfg.Limits.WallTime)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, req.Method, "http://"+addr+req.Path, bytes.NewReader(req.Body))
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid request")
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json")
	for k, v := range req.Headers {
		if len(k) > 256 || len(v) > 4096 || strings.ContainsAny(k+v, "\r\n") {
			return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid header")
		}
		if !strings.EqualFold(k, "Content-Type") && !strings.EqualFold(k, "Host") {
			r.Header.Set(k, v)
		}
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return nil, httpx.Errorf(httpx.CodeTimeout, "OCI request timed out")
		}
		return nil, httpx.Errorf(httpx.CodeUnavailable, "OCI request failed")
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, int64(d.cfg.Limits.MaxResponseBytes)+1))
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "OCI response failed")
	}
	if len(body) > d.cfg.Limits.MaxResponseBytes {
		return nil, httpx.Errorf(httpx.CodeQuota, "response exceeds size limit")
	}
	if !json.Valid(body) {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "OCI response must be JSON")
	}
	headers := map[string]string{}
	for k, v := range res.Header {
		headers[k] = strings.Join(v, ", ")
	}
	return &backend.Response{Status: res.StatusCode, Headers: headers, Body: body}, nil
}
