package safety

import (
	"os"
	"path/filepath"
	"testing"
)

// newBypassPolicy returns a policy with the default allowlist over a
// project that holds a few secret and protected files.
func newBypassPolicy(t *testing.T) (*Policy, string) {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"src", ".git/hooks", "vendor/lib/.git", ".reppu/backups", "sub"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	for _, f := range []string{"main.go", ".env", "server.key", "src/a.go", "sub/x.txt"} {
		os.WriteFile(filepath.Join(root, f), []byte("x"), 0o644)
	}
	os.Symlink(filepath.Join(root, ".env"), filepath.Join(root, "harmless.txt"))
	os.Symlink(filepath.Join(t.TempDir(), "nope"), filepath.Join(root, "dangling"))
	return &Policy{
		Root: root,
		Allow: []string{"ls", "cat", "head", "tail", "wc", "grep", "rg", "find", "pwd", "echo",
			"go build", "go vet", "go test", "gofmt", "git status", "git diff", "git log", "tee"},
		AlwaysAsk: []string{"rm", "git push", "sudo", "curl"},
	}, root
}

func TestApprovalBypasses(t *testing.T) {
	p, _ := newBypassPolicy(t)
	cases := []struct {
		cmd  string
		want Decision
	}{
		// Normal commands keep working.
		{"go build ./...", Allow},
		{"ls -la", Allow},
		{"echo hi > out.txt", Allow},
		{"echo hi >> sub/out.txt", Allow},
		{"cat main.go | grep x", Allow},
		{"go test ./... 2>&1 | tail -20", Allow},
		{"echo oops >&2", Allow},
		{"echo oops 1>&2", Allow},
		{"echo oops >& 2", Allow},
		{"ls 2>&-", Allow},
		{"go vet ./... &>/dev/null", Allow},
		{"go vet ./... &>> log.txt", Allow},
		{"echo $((1+2))", Allow},
		{"echo $(( (1 + 2) * 3 ))", Allow},
		{"grep -n 'foo$' main.go", Allow},
		{"grep -rn TODO src", Allow},
		{"cat src/*.go", Allow},
		{"CGO_ENABLED=0 go build ./...", Allow},
		{"ls # it's a comment", Allow},
		{"echo \"it's fine\"", Allow},
		{"gofmt -l .", Allow},

		// 1: >&FILE writes a file.
		{"echo x >&/home/u/.bashrc", Ask},
		{"echo x >& /home/u/.bashrc", Ask},
		{"echo x 2>&/etc/passwd", Ask},
		{"echo x >&2x", Allow}, // a file named 2x inside the project
		{"echo x &>/home/u/.bashrc", Ask},
		{"echo x &>>/home/u/.bashrc", Ask},
		{"echo x >&$F", Ask},
		{"> ~/.bashrc", Ask},
		{"echo x > dangling", Ask},

		// 3: protected paths inside the root.
		{"echo x > .git/hooks/pre-commit", Ask},
		{"echo x >> .git/config", Ask},
		{"echo x > vendor/lib/.git/config", Ask},
		{"echo x > .reppu/backups/s/index.json", Ask},
		{"echo SECRET=1 > .env.local", Ask},
		{"echo x | tee .env", Ask},
		{"echo x | tee -a id_rsa", Ask},
		{"go build -o .git/hooks/post-checkout .", Ask},
		{"go build -o=.git/x .", Ask},
		{"echo x > server.key", Ask},

		// 4: reading secret files.
		{"cat .env", Ask},
		{"head -5 server.key", Ask},
		{"tail ./.env", Ask},
		{"grep KEY .env", Ask},
		{"cat .env*", Ask},
		{"cat *.key", Ask},
		{"cat harmless.txt", Ask}, // symlink to .env
		{"cat < .env", Ask},
		{"echo $(< .env)", Ask},
		{"cat ~/.ssh/id_rsa", Ask},
		{"cat $HOME/.ssh/id_rsa", Ask},
		{"cat $F", Ask},
		{"cat $(echo .env)", Ask},
		{"cat .{e,}nv", Ask},
		{"grep -r PASSWORD .", Ask},
		{"grep -R PASSWORD", Ask},
		{"grep --file=.env x", Ask},
		{"rg PASSWORD", Ask}, // server.key is not hidden

		// 5: $(( … ) …) is a command substitution.
		{"echo $((rm -rf .) )", Ask},
		{"echo $((x))", Ask},
		{"echo $((a[$(rm -rf .)]))", Ask},
		{"echo $[1+2]", Ask},
		{"((ls))", Ask},

		// 9: quoting bash reads differently.
		{"echo $'a\\'b'; rm -rf src", Ask},
		{"echo $'a\\'b' ; ls", Ask},
		{"cat <<EOF\nit's\nEOF\nrm -rf src", Ask},
		{"cat <<EOF\nit's\nEOF\n; rm -rf src", Ask},
		{"cat <<'EOF'\nit's \"\nEOF\nrm -rf src", Ask},
		{"cat <<EOF\n$(rm -rf src)\nEOF", Ask},
		{"cat > x.go <<EOF\n`rm -rf src`\nEOF", Ask},
		{"cat <<EOF\nno end", Ask},
		{"cat <<EOF", Ask},
		{"cat <<EOF > /etc/x\nhi\nEOF", Ask},
		{"cat > .git/hooks/pre-commit <<'EOF'\n#!/bin/sh\nEOF", Ask},
		{"cat <<A <<B\na\nA\nb\nB\nrm x", Ask},
		{"cat < .env <<EOF\nx\nEOF", Ask},
		{"echo $((1<<2))", Allow},

		// Here-documents that are plain data run without asking.
		{"cat <<'EOF'\nhi\nEOF", Allow},
		{"cat > notes.txt <<'EOF'\nit's $(not run) `either`\nEOF", Allow},
		{"cat > notes.txt <<EOF\nit's plain; rm -rf / is just text\nEOF", Allow},
		{"cat <<-EOF > out.txt\n\thello\n\tEOF\nls", Allow},
		{"cat <<A <<\"B\"\na\nA\nb $(x)\nB\nls", Allow},
		{"grep x <<< \"$v\"", Allow},
		{"grep x <<< \"$(rm -rf src)\"", Ask},
		{"echo 'unterminated", Ask},
		{"echo \"unterminated", Ask},
		{"echo `ls", Ask},
		{"echo $(ls", Ask},

		// Assignments that change what runs.
		{"PATH=.:$PATH ls", Ask},
		{"PATH=. ; ls", Ask},
		{"LD_PRELOAD=./x.so ls", Ask},
		{"GOFLAGS=-toolexec=./x go build", Ask},
		{"x='a[$(id)]'; echo $((x))", Ask},
	}
	for _, c := range cases {
		v := p.Check(c.cmd)
		if v.Decision != c.want {
			t.Errorf("%q: got %v (%s) want %v", c.cmd, v.Decision, v.Reason, c.want)
		}
	}
}

func TestSplitCommandArithVsSubst(t *testing.T) {
	cases := map[string][]string{
		"echo $((1+2))":         {"echo $((1+2))"},
		"echo $((rm -rf .) )":   {"(rm -rf .)", "echo SUBST"},
		"echo $( (ls) )":        {"(ls)", "echo SUBST"},
		"ls\t# x\nrm y":         {"ls", "rm y"},
		"echo x >&/tmp/y; ls":   {"echo x >&/tmp/y", "ls"},
		"echo x &>/tmp/y && ls": {"echo x &>/tmp/y", "ls"},
	}
	for in, want := range cases {
		got := SplitCommand(in)
		if len(got) != len(want) {
			t.Errorf("%q: got %q want %q", in, got, want)
			continue
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%q: got %q want %q", in, got, want)
				break
			}
		}
	}
	if ws := Words("(rm -rf .)"); len(ws) != 3 || ws[0] != "rm" {
		t.Errorf("words = %q", ws)
	}
}

func TestWriteTargetsFdDup(t *testing.T) {
	cases := map[string][]string{
		"echo x >&2":          nil,
		"cmd 2>&1":            nil,
		"cmd >&-":             nil,
		"echo x >&/etc/y":     {"/etc/y"},
		"echo x >&2x":         {"2x"},
		"echo x >& out":       {"out"},
		"echo x 2>&file":      {"file"},
		"echo x &>out":        {"out"},
		"echo x > a 2> b":     {"a", "b"},
		"go build -o=bin/x .": {"bin/x"},
	}
	for in, want := range cases {
		got := writeTargets(in)
		if len(got) != len(want) {
			t.Errorf("%q: got %q want %q", in, got, want)
			continue
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%q: got %q want %q", in, got, want)
			}
		}
	}
}

func TestProtectedWriteNestedGit(t *testing.T) {
	for _, p := range []string{".git", ".git/config", "vendor/x/.git/hooks/pre-commit", "a/.git"} {
		if ProtectedWrite(p) == "" {
			t.Errorf("%s should be protected", p)
		}
	}
	for _, p := range []string{".gitignore", "a/.github/workflows/x.yml", "git/x", "a/.gitmodules"} {
		if ProtectedWrite(p) != "" {
			t.Errorf("%s should not be protected", p)
		}
	}
}
