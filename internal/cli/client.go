package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
)

type Client struct {
	BaseURL, Token string
	HTTP           *http.Client
}

func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+"/api/v1"+path, reader)
	if err != nil {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid server URL: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		var ne net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			return httpx.Errorf(httpx.CodeTimeout, "request timed out")
		}
		return httpx.Errorf(httpx.CodeUnavailable, "server unavailable; is `smush serve` running at %s?", c.BaseURL)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var envelope struct {
			Error *httpx.Problem `json:"error"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&envelope) == nil && envelope.Error != nil {
			return envelope.Error
		}
		return httpx.Errorf(httpx.CodeInternal, "server returned HTTP %d", resp.StatusCode)
	}
	if out != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}
func resolveToken(home string) (string, error) {
	if token := os.Getenv("SMUSH_TOKEN"); token != "" {
		return token, nil
	}
	p, err := config.ResolvePaths(home)
	if err != nil {
		return "", err
	}
	path := p.AdminTokenFile()
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return "", httpx.Errorf(httpx.CodeForbidden, "token file permissions are too open; run chmod 600 %s", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	return strings.TrimSpace(string(b)), err
}
