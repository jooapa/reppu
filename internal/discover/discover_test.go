package discover

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"reppu/internal/config"
	"reppu/internal/llm"
)

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return strings.TrimPrefix(s.URL, "http://")
}

func TestFind(t *testing.T) {
	llama := serve(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":"gemma","owned_by":"llamacpp","meta":{"n_ctx":32768},"architecture":{"input_modalities":["text","image"]}}]}`)
	})
	loading := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"Loading model","code":503}}`, 503)
	})
	web := serve(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "<html>") })
	mine := serve(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"data":[{"id":"a"},{"id":"b"}]}`) })

	got := find(context.Background(), map[string]config.Backend{
		"mine": {URL: "http://" + mine + "/v1", Model: "b"},
		"off":  {URL: "http://127.0.0.1:1/v1", Model: "auto"},
	}, []string{llama, loading, web, mine})
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	if s := got[0]; s.Name != "mine" || s.Found || s.Model != "b" {
		t.Errorf("configured: %+v", s)
	}
	port := func(a string) string { return a[strings.LastIndex(a, ":")+1:] }
	if s := got[1]; s.Name != "llama-"+port(llama) || !s.Found || s.Kind != "llama-server" || s.Context != 32768 || s.Vision != llm.VisionYes {
		t.Errorf("llama-server: %+v", s)
	}
	if s := got[2]; s.Name != "llama-"+port(loading) || !s.Loading {
		t.Errorf("loading: %+v", s)
	}
}

func TestParseListen(t *testing.T) {
	for line, want := range map[string]string{
		"0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000 0 1":                                                 "127.0.0.1:8080",
		"0: 00000000:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000 0 1":                                                 "127.0.0.1:8080",
		"0: 00000000000000000000000001000000:1F90 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000 0 1": "[::1]:8080",
		"0: 4400A8C0:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000 0 1":                                                 "", // another interface
		"0: 0100007F:1F90 0100007F:9999 01 00000000:00000000 00:00000000 00000000  1000 0 1":                                                 "", // not listening
		"  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode":                                   "",
	} {
		addr, port, uid, ok := parseListen(line)
		if addr != want || ok != (want != "") || ok && (port != 8080 || uid != 1000) {
			t.Errorf("%s: %q %d %d %v", line, addr, port, uid, ok)
		}
	}
}
