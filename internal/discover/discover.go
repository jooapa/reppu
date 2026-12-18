// Package discover finds the AI servers that are running: the configured
// backends plus OpenAI-compatible servers listening on this machine.
package discover

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"reppu/internal/config"
	"reppu/internal/llm"
)

// Server is one running server.
type Server struct {
	Name    string // backend name
	Kind    string // llama-server, KoboldCpp, Extensa, …
	Model   string
	Context int // 0: not reported
	Vision  llm.Vision
	Loading bool // up, but its model is still loading
	// Found is true for a server that is not in the config.
	Found   bool
	Backend config.Backend
}

// knownPorts are the usual ports of local AI servers: llama-server (new and
// old default), KoboldCpp, Extensa, Ollama, LM Studio, vLLM, TabbyAPI.
var knownPorts = []int{9931, 8080, 5001, 8087, 11434, 1234, 8000, 5000}

const probeTimeout = 2 * time.Second

// Find returns the running servers, configured ones first. Besides the
// configured URLs it only contacts this machine.
func Find(ctx context.Context, backends map[string]config.Backend) []Server {
	return find(ctx, backends, localAddrs())
}

func find(ctx context.Context, backends map[string]config.Backend, addrs []string) []Server {
	var todo []Server
	seen := map[string]bool{}
	names := make([]string, 0, len(backends))
	for n := range backends {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		todo = append(todo, Server{Name: n, Backend: backends[n]})
		if hp, err := llm.HostPort(backends[n].URL); err == nil {
			seen[strings.Replace(hp, "localhost:", "127.0.0.1:", 1)] = true
		}
	}
	for _, a := range addrs {
		if !seen[a] {
			seen[a] = true
			todo = append(todo, Server{Found: true, Backend: config.Backend{URL: "http://" + a + "/v1", Model: "auto",
				Effort: config.CapProbe, Tools: config.CapProbe}})
		}
	}
	ok := make([]bool, len(todo))
	var wg sync.WaitGroup
	for i := range todo {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok[i] = probe(ctx, &todo[i])
		}()
	}
	wg.Wait()
	var out []Server
	for i, s := range todo {
		if ok[i] {
			out = append(out, s)
		}
	}
	return out
}

// probe asks one server for its models and fills in s.
func probe(ctx context.Context, s *Server) bool {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	hp, err := llm.HostPort(s.Backend.URL)
	if err != nil {
		return false
	}
	c := llm.NewClient(s.Name, s.Backend.URL, s.Backend.Model, "", probeTimeout, []string{hp})
	c.RetryDelays = nil
	ms, err := c.Models(ctx)
	var he *llm.HTTPError
	if errors.As(err, &he) && he.Status == 503 && strings.Contains(he.Body, "Loading model") {
		s.Loading = true // llama-server
		s.Kind = "llama-server"
	} else if err != nil || len(ms) == 0 || ms[0].ID == "" {
		return false
	} else {
		m := ms[0]
		for _, x := range ms {
			if x.ID == s.Backend.Model {
				m = x
			}
		}
		c.Model = m.ID
		s.Model, s.Context, s.Kind = m.ID, m.Context(), kind(m.OwnedBy)
		s.Vision = c.DetectVision(ctx)
	}
	if s.Found {
		u, err := url.Parse(s.Backend.URL)
		if err != nil {
			return false
		}
		short := map[string]string{"llama-server": "llama", "KoboldCpp": "kobold", "Extensa": "extensa", "Ollama": "ollama"}[s.Kind]
		if short == "" {
			short = "server"
		}
		s.Name = short + "-" + u.Port()
	}
	return true
}

func kind(ownedBy string) string {
	switch strings.ToLower(ownedBy) {
	case "llamacpp":
		return "llama-server"
	case "koboldcpp":
		return "KoboldCpp"
	case "extensa":
		return "Extensa"
	case "library":
		return "Ollama"
	case "vllm":
		return "vLLM"
	}
	return "server"
}

// localAddrs returns the local addresses worth asking: everything the user
// is listening on, plus known AI ports whoever runs them.
func localAddrs() []string {
	known := map[int]bool{}
	for _, p := range knownPorts {
		known[p] = true
	}
	var out []string
	read := false
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		fh, err := os.Open(f)
		if err != nil {
			continue
		}
		read = true
		sc := bufio.NewScanner(fh)
		for sc.Scan() {
			if a, port, uid, ok := parseListen(sc.Text()); ok && (uid == os.Getuid() || known[port]) {
				out = append(out, a)
			}
		}
		fh.Close()
	}
	if !read { // no /proc: try the known ports
		for _, p := range knownPorts {
			out = append(out, fmt.Sprintf("127.0.0.1:%d", p))
		}
	}
	sort.Strings(out)
	return out
}

// parseListen reads a line of /proc/net/tcp{,6}. ok is true for a socket
// that listens on a loopback or wildcard address; addr is how to reach it.
func parseListen(line string) (addr string, port, uid int, ok bool) {
	f := strings.Fields(line)
	if len(f) < 8 || f[3] != "0A" {
		return
	}
	h, p, found := strings.Cut(f[1], ":")
	raw, err := hex.DecodeString(h)
	n, err2 := strconv.ParseUint(p, 16, 16)
	uid, err3 := strconv.Atoi(f[7])
	if !found || err != nil || err2 != nil || err3 != nil || len(raw)%4 != 0 {
		return
	}
	for i := 0; i+3 < len(raw); i += 4 { // each 32-bit word is little-endian
		raw[i], raw[i+1], raw[i+2], raw[i+3] = raw[i+3], raw[i+2], raw[i+1], raw[i]
	}
	ip := net.IP(raw)
	host := "127.0.0.1"
	switch {
	case ip.IsUnspecified():
	case ip.IsLoopback() && ip.To4() != nil:
		host = ip.String()
	case ip.IsLoopback():
		host = "::1"
	default:
		return
	}
	return net.JoinHostPort(host, strconv.Itoa(int(n))), int(n), uid, true
}
