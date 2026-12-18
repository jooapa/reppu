package ctx

import (
	"io"
	"os"
	"strings"

	"reppu/internal/safety"
)

// docTokenCap bounds the AGENTS.md / REPPU.md excerpt.
const docTokenCap = 1500

// ProjectDocs returns an excerpt of REPPU.md or AGENTS.md (first found of
// each, REPPU.md first), capped at about 1,500 tokens.
//
// The files go into every prompt, so they are read through the path policy:
// a symlink that resolves outside the project (AGENTS.md -> ~/.ssh/id_rsa)
// or to a secret file is skipped, and only regular files are read.
func ProjectDocs(root string) string {
	pp, err := safety.NewPathPolicy(root)
	if err != nil {
		return ""
	}
	maxBytes := int(docTokenCap * 3.6)
	var parts []string
	for _, name := range []string{"REPPU.md", "AGENTS.md"} {
		data := readDoc(pp, name, maxBytes+1)
		if len(data) == 0 {
			continue
		}
		parts = append(parts, "From "+name+":\n"+strings.TrimSpace(string(data)))
	}
	s := strings.Join(parts, "\n\n")
	if len(s) > maxBytes {
		cut := strings.LastIndexByte(s[:maxBytes], '\n')
		if cut < maxBytes/2 {
			cut = maxBytes
		}
		s = strings.ToValidUTF8(s[:cut], "") + "\n[… truncated]"
	}
	return s
}

// readDoc reads at most limit bytes of a project doc, or nil when it is
// missing, outside the project, a secret file or not a regular file.
func readDoc(pp *safety.PathPolicy, name string, limit int) []byte {
	abs, rel, err := pp.Resolve(name)
	if err != nil || safety.IsSecretFile(rel) {
		return nil
	}
	st, err := os.Stat(abs)
	if err != nil || !st.Mode().IsRegular() {
		return nil
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, int64(limit)))
	return data
}
