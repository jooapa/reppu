// Package safety holds the path policy, command approval, the Landlock
// sandbox, backups/undo and secret redaction.
package safety

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ErrOutside is returned for paths outside the project root.
var ErrOutside = errors.New("path outside project")

// PathPolicy resolves model-supplied paths against the project root.
type PathPolicy struct {
	Root string // absolute, symlinks resolved
}

// NewPathPolicy resolves root and returns a policy for it.
func NewPathPolicy(root string) (*PathPolicy, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("project root: %w", err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("project root: %w", err)
	}
	return &PathPolicy{Root: real}, nil
}

// Within reports whether p (absolute, clean) is the root or below it.
func Within(root, p string) bool {
	if p == root {
		return true
	}
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// Resolve turns a model-supplied path into an absolute path inside the root.
// Symlinks are resolved (for a new file, those of its nearest existing
// ancestor); the result must stay inside the root.
func (pp *PathPolicy) Resolve(p string) (abs string, rel string, err error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", "", errors.New("empty path")
	}
	if strings.ContainsRune(p, 0) {
		return "", "", errors.New("invalid path")
	}
	if strings.HasPrefix(p, "~") {
		return "", "", ErrOutside
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(pp.Root, p)
	}
	p = filepath.Clean(p)
	if !Within(pp.Root, p) {
		return "", "", ErrOutside
	}
	// Resolve symlinks of the longest existing prefix.
	existing := p
	var rest []string
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", "", ErrOutside
		}
		rest = append([]string{filepath.Base(existing)}, rest...)
		existing = parent
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		// Dangling symlink: refuse rather than guess where it points.
		return "", "", fmt.Errorf("%w (broken symlink)", ErrOutside)
	}
	full := filepath.Join(append([]string{real}, rest...)...)
	if !Within(pp.Root, full) {
		return "", "", ErrOutside
	}
	r, _ := filepath.Rel(pp.Root, full)
	return full, filepath.ToSlash(r), nil
}

var secretName = regexp.MustCompile(`^(\.env.*|.*\.pem|.*\.key|id_.*|credentials.*)$`)

// IsSecretFile reports whether reading rel needs explicit user approval.
func IsSecretFile(rel string) bool {
	return secretName.MatchString(filepath.Base(rel))
}

// ProtectedWrite reports why writing rel needs explicit approval, or "".
func ProtectedWrite(rel string) string {
	r := filepath.ToSlash(rel)
	// Any .git segment: nested repositories and vendored clones have hooks
	// and config that run code just like the root repository's.
	for _, seg := range strings.Split(r, "/") {
		if seg == ".git" {
			return "git internals"
		}
	}
	if r == ".reppu/backups" || strings.HasPrefix(r, ".reppu/backups/") {
		return "reppu backups"
	}
	// The same names the read tool asks about: writing or editing a secret
	// file can reveal it (diffs, similar lines) as well as change it.
	if IsSecretFile(r) {
		return "secret file"
	}
	return ""
}

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`sk-[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`ghp_[A-Za-z0-9]{30,}`),
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
}

// Redact replaces common token formats with [REDACTED].
func Redact(s string) string {
	for _, re := range secretPatterns {
		if re.MatchString(s) {
			s = re.ReplaceAllString(s, "[REDACTED]")
		}
	}
	return s
}

var secretEnv = regexp.MustCompile(`(?i)(token|secret|password|api_?key|credential)`)

// CleanEnv returns env without secret-looking variables, plus fixed extras.
func CleanEnv(env []string, extra ...string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if secretEnv.MatchString(k) {
			continue
		}
		skip := false
		for _, e := range extra {
			ek, _, _ := strings.Cut(e, "=")
			if ek == k {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	return append(out, extra...)
}
