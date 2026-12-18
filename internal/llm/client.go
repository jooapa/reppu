package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"
)

// UnreachableError reports that the backend could not be contacted.
type UnreachableError struct {
	Name, HostPort, Hint string
	Err                  error
}

func (e *UnreachableError) Error() string {
	msg := fmt.Sprintf("%s is not running at %s.", e.Name, e.HostPort)
	if e.Hint != "" {
		msg += " Start it with: " + e.Hint
	}
	return msg
}

func (e *UnreachableError) Unwrap() error { return e.Err }

// HTTPError is a non-2xx response.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("server returned HTTP %d: %s", e.Status, e.Body)
}

// ErrStalled is returned when no bytes arrive for the stall timeout.
var ErrStalled = errors.New("no data from server within the stall timeout")

// Client talks to one OpenAI-compatible backend.
type Client struct {
	Name         string
	BaseURL      string // e.g. http://127.0.0.1:8080/v1
	Model        string
	StartHint    string
	StallTimeout time.Duration
	HTTP         *http.Client
	// RetryDelays are waits before retrying connection errors (default 1s, 3s).
	RetryDelays []time.Duration
	// SendEffort is true when the backend accepts reasoning_effort.
	SendEffort bool
	// Vision says whether the model can see images.
	Vision Vision
	// LoadImage returns the stored copy of an attached image.
	LoadImage func(file string) ([]byte, error)
	// OnToken, if set, is called for each streamed piece of a reply.
	OnToken func(reasoning bool)

	imageState map[string]int // by stored name: imageAccepted or imageRefused
	models     []ModelInfo    // the last answer of Models
}

// NewClient returns a client using a transport that may only dial the given
// host:port addresses.
func NewClient(name, baseURL, model, hint string, stall time.Duration, allowed []string) *Client {
	return &Client{
		Name: name, BaseURL: strings.TrimRight(baseURL, "/"), Model: model, StartHint: hint,
		StallTimeout: stall,
		HTTP:         &http.Client{Transport: RestrictedTransport(allowed)},
		RetryDelays:  []time.Duration{time.Second, 3 * time.Second},
	}
}

// HostPort returns the host:port of a base URL, adding the default port.
func HostPort(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	host := u.Host
	if u.Port() == "" {
		if u.Scheme == "https" {
			host = net.JoinHostPort(u.Hostname(), "443")
		} else {
			host = net.JoinHostPort(u.Hostname(), "80")
		}
	}
	return host, nil
}

// ErrDialBlocked is returned when reppu tries to contact an unlisted host.
var ErrDialBlocked = errors.New("connection blocked: host is not a configured backend")

// RestrictedTransport returns an http.Transport whose dialer refuses any
// address not in allowed. Addresses are compared before any DNS lookup.
func RestrictedTransport(allowed []string) *http.Transport {
	set := map[string]bool{}
	for _, a := range allowed {
		set[a] = true
	}
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy: nil, // never use a proxy from the environment
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !set[addr] {
				return nil, fmt.Errorf("%w: %s", ErrDialBlocked, addr)
			}
			return d.DialContext(ctx, network, addr)
		},
		MaxIdleConns:          2,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 0,
		DisableCompression:    true,
	}
}

func (c *Client) hostPort() string {
	hp, err := HostPort(c.BaseURL)
	if err != nil {
		return c.BaseURL
	}
	return hp
}

func isConnErr(err error) bool {
	if errors.Is(err, ErrDialBlocked) {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	return false
}

// do sends a request, retrying connection errors before the first byte.
func (c *Client) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	var lastErr error
	delays := append([]time.Duration{0}, c.RetryDelays...)
	for _, d := range delays {
		if d > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(d):
			}
		}
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
		if err != nil {
			return nil, err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := c.HTTP.Do(req)
		if err == nil {
			if resp.StatusCode/100 != 2 {
				b, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
				resp.Body.Close()
				return nil, &HTTPError{Status: resp.StatusCode, Body: strings.TrimSpace(string(b))}
			}
			return resp, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !isConnErr(err) {
			return nil, err
		}
		lastErr = err
	}
	return nil, &UnreachableError{Name: c.Name, HostPort: c.hostPort(), Hint: c.StartHint, Err: lastErr}
}

// Result is a complete response.
type Result struct {
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        *Usage
	Start        time.Time
	FirstByte    time.Time // first content/reasoning/tool byte
	End          time.Time
	Cancelled    bool
}

// GenDuration returns generation time (first token to end), or total time.
func (r *Result) GenDuration() time.Duration {
	if !r.FirstByte.IsZero() {
		return r.End.Sub(r.FirstByte)
	}
	return r.End.Sub(r.Start)
}

// TokPerSec is completion tokens per second of generation time.
func (r *Result) TokPerSec() float64 {
	if r.Usage == nil {
		return 0
	}
	d := r.GenDuration().Seconds()
	if d <= 0 {
		return 0
	}
	return float64(r.Usage.CompletionTokens) / d
}

// stallReader cancels the request when no bytes arrive for the timeout.
type stallReader struct {
	r       io.Reader
	timer   *time.Timer
	timeout time.Duration
	mu      sync.Mutex
	stalled bool
}

func (s *stallReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		s.timer.Reset(s.timeout)
	}
	return n, err
}

// Stream sends req with stream=true and calls onEvent for each event.
// onEvent may return a non-nil error to abort the stream (the partial result
// is returned together with that error).
func (c *Client) Stream(ctx context.Context, req Request, onEvent func(Event) error) (*Result, error) {
	req.Model = c.Model
	req.Stream = true
	req.StreamOptions = &StreamOptions{IncludeUsage: true}
	body, images, err := c.encode(req)
	if err != nil {
		return nil, err
	}
	res := &Result{Start: time.Now()}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := c.StallTimeout
	if stall <= 0 {
		stall = 600 * time.Second
	}
	timer := time.AfterFunc(stall, func() { cancel(ErrStalled) })
	defer timer.Stop()
	resp, err := c.do(ctx, http.MethodPost, "/chat/completions", body)
	err = c.noteImages(images, err)
	if err != nil {
		if cause := context.Cause(ctx); errors.Is(cause, ErrStalled) {
			return nil, ErrStalled
		}
		return nil, err
	}
	defer resp.Body.Close()
	timer.Reset(stall)
	sr := &stallReader{r: resp.Body, timer: timer, timeout: stall}
	var acc Accumulator
	var abortErr error
	err = ReadSSE(sr, func(data []byte) error {
		ev, err := acc.Feed(data)
		if err != nil {
			return err
		}
		if (ev.Content != "" || ev.Reasoning != "" || ev.ToolStart != "" || ev.ToolArgs > 0) && res.FirstByte.IsZero() {
			res.FirstByte = time.Now()
		}
		if c.OnToken != nil && (ev.Content != "" || ev.Reasoning != "") {
			c.OnToken(ev.Content == "")
		}
		if onEvent != nil {
			if e := onEvent(ev); e != nil {
				abortErr = e
				return e
			}
		}
		return nil
	})
	res.End = time.Now()
	acc.Finish()
	res.Content, res.Reasoning = acc.Content, acc.Reasoning
	res.ToolCalls = acc.ToolCalls()
	res.FinishReason = acc.FinishReason
	res.Usage = acc.Usage
	if abortErr != nil {
		return res, abortErr
	}
	if err != nil {
		if cause := context.Cause(ctx); errors.Is(cause, ErrStalled) {
			return res, ErrStalled
		}
		if ctx.Err() != nil {
			res.Cancelled = true
			return res, ctx.Err()
		}
		return res, fmt.Errorf("read stream: %w", err)
	}
	return res, nil
}

// Complete sends a non-streaming request (used for probes and summaries).
func (c *Client) Complete(ctx context.Context, req Request) (*Result, error) {
	req.Model = c.Model
	req.Stream = false
	req.StreamOptions = nil
	body, images, err := c.encode(req)
	if err != nil {
		return nil, err
	}
	res := &Result{Start: time.Now()}
	resp, err := c.do(ctx, http.MethodPost, "/chat/completions", body)
	err = c.noteImages(images, err)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		Choices []struct {
			Message struct {
				Content          string     `json:"content"`
				ReasoningContent string     `json:"reasoning_content"`
				Reasoning        string     `json:"reasoning"`
				ToolCalls        []ToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *Usage `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	res.End = time.Now()
	res.Usage = out.Usage
	if len(out.Choices) > 0 {
		m := out.Choices[0].Message
		res.Content = m.Content
		res.Reasoning = m.ReasoningContent
		if res.Reasoning == "" {
			res.Reasoning = m.Reasoning
		}
		res.ToolCalls = m.ToolCalls
		res.FinishReason = out.Choices[0].FinishReason
	}
	return res, nil
}

// ModelInfo is one entry of /v1/models.
type ModelInfo struct {
	ID          string `json:"id"`
	MaxModelLen int    `json:"max_model_len"`
	OwnedBy     string `json:"owned_by"`
	// llama-server's extras.
	Meta struct {
		NCtx int `json:"n_ctx"`
	} `json:"meta"`
	Architecture struct {
		Input []string `json:"input_modalities"`
	} `json:"architecture"`
}

// Context is the context size the server reports (0: it does not say).
func (m ModelInfo) Context() int {
	if m.MaxModelLen > 0 {
		return m.MaxModelLen
	}
	return m.Meta.NCtx
}

// Models lists the server's models.
func (c *Client) Models(ctx context.Context) ([]ModelInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := c.do(ctx, http.MethodGet, "/models", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		Data []ModelInfo `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode models: %w", err)
	}
	c.models = out.Data
	return out.Data, nil
}

// DetectVision asks the server whether its model can see images, after
// Models or ResolveModel. llama-server says so in its model list, KoboldCpp
// in its version information; others stay unknown.
func (c *Client) DetectVision(ctx context.Context) Vision {
	if len(c.models) == 0 {
		return VisionUnknown
	}
	m := c.models[0]
	for _, x := range c.models {
		if x.ID == c.Model {
			m = x
		}
	}
	if in := m.Architecture.Input; len(in) > 0 {
		for _, k := range in {
			if k == "image" {
				return VisionYes
			}
		}
		return VisionNo
	}
	if m.OwnedBy != "koboldcpp" {
		return VisionUnknown
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(c.BaseURL, "/v1")+"/api/extra/version", nil)
	if err != nil {
		return VisionUnknown
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return VisionUnknown
	}
	defer resp.Body.Close()
	var v struct {
		Vision *bool `json:"vision"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&v) != nil || v.Vision == nil {
		return VisionUnknown
	}
	if *v.Vision {
		return VisionYes
	}
	return VisionNo
}
