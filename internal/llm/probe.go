package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"reppu/internal/safety"
)

// Caps are the detected capabilities of a backend.
type Caps struct {
	Model       string `json:"model"`
	MaxModelLen int    `json:"max_model_len"`
	Tools       bool   `json:"tools"`
	Probed      string `json:"probed"`
}

// CapsCache is the on-disk capability cache keyed by URL+model.
type CapsCache struct {
	Path    string
	Entries map[string]Caps `json:"entries"`
}

// LoadCapsCache reads the cache file; a missing or bad file gives an empty cache.
func LoadCapsCache(path string) *CapsCache {
	c := &CapsCache{Path: path, Entries: map[string]Caps{}}
	if b, err := os.ReadFile(path); err == nil {
		var m map[string]Caps
		if json.Unmarshal(b, &m) == nil && m != nil {
			c.Entries = m
		}
	}
	return c
}

// Key returns the cache key for a backend.
func CapsKey(url, model string) string { return url + "|" + model }

// Save writes the cache (0600, directory 0700).
func (c *CapsCache) Save() error {
	if err := os.MkdirAll(filepath.Dir(c.Path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c.Entries, "", "  ")
	return safety.AtomicWrite(c.Path, b, 0o600)
}

// ResolveModel returns the model id to use; "auto" picks the first listed id.
// It also returns max_model_len when present.
func (c *Client) ResolveModel(ctx context.Context) (string, int, error) {
	ms, err := c.Models(ctx)
	if err != nil {
		return "", 0, err
	}
	if len(ms) == 0 {
		return "", 0, fmt.Errorf("%s lists no models", c.Name)
	}
	if c.Model == "" || c.Model == "auto" {
		return ms[0].ID, ms[0].Context(), nil
	}
	for _, m := range ms {
		if m.ID == c.Model {
			return m.ID, m.Context(), nil
		}
	}
	return c.Model, 0, nil
}

// ProbeTools sends one tiny request with a dummy tool and tool_choice
// "required". It reports whether a structured tool call came back.
func (c *Client) ProbeTools(ctx context.Context) (bool, error) {
	params := json.RawMessage(`{"type":"object","properties":{"x":{"type":"integer"}},"required":["x"]}`)
	req := Request{
		Messages:   []Message{{Role: "user", Content: "Call ping with x=1."}},
		MaxTokens:  64,
		Tools:      []Tool{{Type: "function", Function: ToolFuncDef{Name: "ping", Description: "Ping.", Parameters: params}}},
		ToolChoice: "required",
	}
	c.offEffort(&req)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	res, err := c.Complete(ctx, req)
	if err != nil {
		if _, ok := err.(*HTTPError); ok {
			return false, nil
		}
		return false, err
	}
	for _, tc := range res.ToolCalls {
		if tc.Function.Name == "ping" {
			return true, nil
		}
	}
	return false, nil
}

// offEffort turns thinking off for probes when the backend supports effort.
func (c *Client) offEffort(req *Request) {
	if c.SendEffort {
		req.ReasoningEffort = "off"
	}
	req.Temperature = Float(0)
}
