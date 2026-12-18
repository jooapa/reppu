package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const pngData = "\x89PNG\r\n\x1a\n0000"

func imageClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := NewClient("x", srv.URL+"/v1", "m", "", time.Second, []string{strings.TrimPrefix(srv.URL, "http://")})
	c.LoadImage = func(f string) ([]byte, error) {
		if f == "0123456789abcdef.png" {
			return []byte(pngData), nil
		}
		return nil, errors.New("missing")
	}
	return c
}

func TestImageMarkersBecomeParts(t *testing.T) {
	c := imageClient(t, func(http.ResponseWriter, *http.Request) {})
	mark := ImageMarker("my [cat].png", "0123456789abcdef.png")
	gone := ImageMarker("old.png", "ffffffffffffffff.png")
	if CountImages(mark+gone) != 2 {
		t.Fatalf("markers not recognized: %q %q", mark, gone)
	}
	body, sent, err := c.encode(Request{Model: "m", Messages: []Message{
		{Role: "system", Content: mark}, {Role: "user", Content: mark + "\n\nwhat is it? " + gone}}})
	if err != nil || len(sent) != 1 {
		t.Fatalf("%v %v", sent, err)
	}
	var out struct {
		Model    string
		Messages []struct {
			Role    string
			Content json.RawMessage
		}
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Model != "m" || len(out.Messages) != 2 {
		t.Fatalf("%s %v", body, err)
	}
	if out.Messages[0].Content[0] != '"' {
		t.Fatal("only user messages carry images")
	}
	user := string(out.Messages[1].Content)
	for _, want := range []string{`{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBOR`, "what is it? [image old.png is not shown: the file is missing]"} {
		if !strings.Contains(user, want) {
			t.Fatalf("lacks %q: %s", want, user)
		}
	}
	c.Vision = VisionNo
	body, sent, _ = c.encode(Request{Messages: []Message{{Role: "user", Content: mark}}})
	if len(sent) != 0 || !strings.Contains(string(body), `"content":"[image my _cat_.png is not shown: this model cannot see images]"`) {
		t.Fatalf("%s", body)
	}
}

func TestRefusedImageIsNotSentAgain(t *testing.T) {
	n := 0
	c := imageClient(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "image_url") {
			http.Error(w, "image input is not supported", 500)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	})
	req := Request{Messages: []Message{{Role: "user", Content: ImageMarker("a.png", "0123456789abcdef.png")}}}
	if _, err := c.Complete(context.Background(), req); err == nil || !strings.Contains(err.Error(), "refused the attached image") {
		t.Fatalf("%v", err)
	}
	if res, err := c.Complete(context.Background(), req); err != nil || res.Content != "ok" || n != 2 {
		t.Fatalf("the conversation is stuck: %v", err)
	}
}

func TestDetectVision(t *testing.T) {
	for models, want := range map[string]Vision{
		`{"id":"m","owned_by":"llamacpp","architecture":{"input_modalities":["text","image"]},"meta":{"n_ctx":4096}}`: VisionYes,
		`{"id":"m","owned_by":"llamacpp","architecture":{"input_modalities":["text"]},"meta":{"n_ctx":4096}}`:         VisionNo,
		`{"id":"m","owned_by":"koboldcpp","max_model_len":4096}`:                                                      VisionYes,
		`{"id":"m","max_model_len":4096}`: VisionUnknown,
	} {
		c := imageClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/extra/version" {
				io.WriteString(w, `{"vision":true}`)
				return
			}
			io.WriteString(w, `{"data":[`+models+`]}`)
		})
		if _, n, err := c.ResolveModel(context.Background()); err != nil || n != 4096 {
			t.Fatalf("context %d %v", n, err)
		}
		if got := c.DetectVision(context.Background()); got != want {
			t.Errorf("%s: %v", models, got)
		}
	}
}
