package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"reppu/internal/llm"
	"reppu/internal/safety"
)

const (
	attachMaxLines = 600
	attachMaxBytes = 48 << 10
)

// MaxImageBytes is the largest image that can be attached.
const MaxImageBytes = 20 << 20

// ImageDir holds the copies of attached images, below the project root.
const ImageDir = ".reppu/images"

// A path with spaces is quoted: @"my photo.png".
var mentionRE = regexp.MustCompile(`(^|\s)@(?:"([^"\n]+)"|([^\s@"]+))`)

// Mentions returns the @path tokens in text, in order, without duplicates.
func Mentions(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range mentionRE.FindAllStringSubmatch(text, -1) {
		// "@main.go," means main.go: drop trailing punctuation.
		p := m[2]
		if p == "" {
			p = strings.TrimRight(m[3], ".,;:!?)]}'\"")
		}
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// AttachFiles reads the files mentioned as @path in the user's text and
// returns them formatted for the model, plus one note per mention for the
// user. Mentions that are not readable files inside the project are left as
// plain text. Explicitly mentioned secret files are allowed (the user asked
// for them) but their known token formats are still redacted.
func (e *Env) AttachFiles(text string) (attach string, notes []string) {
	var sb strings.Builder
	var images []string
	for _, m := range Mentions(text) {
		cands := []string{m}
		var (
			abs, rel string
			st       fs.FileInfo
			reason   string
		)
		for _, c := range cands {
			a, r, bad := e.resolve("read", c)
			if bad != nil {
				if reason == "" {
					reason = strings.TrimPrefix(bad.Output, "error: ")
				}
				continue
			}
			fi, err := os.Stat(a)
			if err != nil {
				if reason == "" {
					reason = "no such file"
					if !errors.Is(err, fs.ErrNotExist) {
						reason = err.Error()
					}
				}
				continue
			}
			abs, rel, st = a, r, fi
			break
		}
		p := m
		if st == nil {
			notes = append(notes, fmt.Sprintf("@%s: %s (left as text)", p, reason))
			continue
		}
		if st.IsDir() {
			ents, _ := os.ReadDir(abs)
			var names []string
			for i, en := range ents {
				if i >= 200 {
					names = append(names, "…")
					break
				}
				n := en.Name()
				if en.IsDir() {
					n += "/"
				}
				names = append(names, n)
			}
			fmt.Fprintf(&sb, "### %s/ (directory, %d entries)\n%s\n\n", rel, len(ents), strings.Join(names, "\n"))
			notes = append(notes, fmt.Sprintf("attached %s/ (directory listing, %d entries)", rel, len(ents)))
			continue
		}
		if isImage(abs) {
			marker, note := e.attachImage(abs, rel, st.Size())
			if marker != "" {
				images = append(images, marker)
			}
			notes = append(notes, note)
			continue
		}
		if st.Size() > maxReadBytes {
			notes = append(notes, fmt.Sprintf("@%s: too large to attach (%d bytes)", rel, st.Size()))
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			notes = append(notes, fmt.Sprintf("@%s: %v", rel, err))
			continue
		}
		if isBinary(data) {
			notes = append(notes, fmt.Sprintf("@%s: binary file, not attached", rel))
			continue
		}
		e.Files.RecordRead(rel, data, e.Step)
		lines := safety.SplitLines(string(data))
		total := len(lines)
		var body strings.Builder
		shown := 0
		for i, l := range lines {
			if i >= attachMaxLines || body.Len() > attachMaxBytes {
				break
			}
			fmt.Fprintf(&body, "%6d\t%s\n", i+1, l)
			shown++
		}
		head := fmt.Sprintf("### %s (%d lines)", rel, total)
		if shown < total {
			head = fmt.Sprintf("### %s (lines 1-%d of %d; read the rest with the read tool)", rel, shown, total)
		}
		fmt.Fprintf(&sb, "%s\n%s\n", head, safety.Redact(body.String()))
		note := fmt.Sprintf("attached %s (%d lines)", rel, total)
		if shown < total {
			note = fmt.Sprintf("attached %s (first %d of %d lines)", rel, shown, total)
		}
		if safety.IsSecretFile(rel) {
			note += " — may contain secrets; known token formats were redacted"
		}
		notes = append(notes, note)
	}
	// Images come first: vision models read them best before the text.
	var blocks []string
	if len(images) > 0 {
		blocks = append(blocks, strings.Join(images, "\n"))
	}
	if sb.Len() > 0 {
		blocks = append(blocks, "Files attached by the user (current contents, numbered lines):\n\n"+strings.TrimRight(sb.String(), "\n"))
	}
	return strings.Join(blocks, "\n\n"), notes
}

// isImage reports whether a file is an image, by its contents.
func isImage(abs string) bool {
	f, err := os.Open(abs)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	return llm.ImageTypes[http.DetectContentType(head[:n])] != ""
}

// attachImage attaches an image file and returns its marker.
func (e *Env) attachImage(abs, rel string, size int64) (marker, note string) {
	if size > MaxImageBytes {
		return "", fmt.Sprintf("@%s: too large to attach (%d MB, the limit is %d MB)", rel, size>>20, MaxImageBytes>>20)
	}
	data, err := os.ReadFile(abs)
	if err == nil {
		marker, err = e.StoreImage(rel, data)
	}
	if err != nil {
		return "", fmt.Sprintf("@%s: not attached: %v", rel, err)
	}
	return marker, fmt.Sprintf("attached image %s (%d KB)", rel, (size+1023)>>10)
}

// StoreImage keeps a copy of an image in .reppu/images (so the conversation
// still has it when the file changes) and returns the marker for it.
func (e *Env) StoreImage(name string, data []byte) (marker string, err error) {
	if e.NoImages {
		return "", errors.New("this server's model cannot see images (llama-server needs --mmproj FILE)")
	}
	if len(data) > MaxImageBytes {
		return "", fmt.Errorf("it is larger than %d MB", MaxImageBytes>>20)
	}
	ext := llm.ImageTypes[http.DetectContentType(data)]
	if ext == "" {
		return "", errors.New("not a PNG, JPEG, GIF, BMP or WebP image")
	}
	sum := sha256.Sum256(data)
	file := hex.EncodeToString(sum[:8]) + "." + ext
	if err := safety.WritePrivate(e.Paths.Root, filepath.Join(e.Paths.Root, ImageDir, file), data); err != nil {
		return "", err
	}
	return llm.ImageMarker(name, file), nil
}
