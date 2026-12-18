package safety

import (
	"os"
	"path/filepath"
	"testing"

	"reppu/internal/config"
)

// defaultPolicy uses the shipped default allowlist and always-ask list.
func defaultPolicy(t *testing.T) *Policy {
	t.Helper()
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644)
	os.WriteFile(filepath.Join(root, ".env"), []byte("K=V\n"), 0o644)
	os.MkdirAll(filepath.Join(root, "sub"), 0o755)
	cfg := config.Default()
	return &Policy{Root: root, Allow: cfg.Approval.Allow, AlwaysAsk: cfg.Approval.AlwaysAsk}
}

// TestEverydayCommandsAllowed pins the commands that must keep running
// without a prompt under the default allowlist.
func TestEverydayCommandsAllowed(t *testing.T) {
	p := defaultPolicy(t)
	for _, cmd := range []string{
		"go build ./...",
		"go test ./...",
		"go vet ./... 2>&1",
		"ls -la",
		"cat main.go",
		"cat main.go | grep package",
		"echo hi > out.txt",
		"gofmt -l .",
		"git status",
		"grep -n func main.go",
		"echo done >&2",
		"go build ./... &>/dev/null",
		"wc -l main.go",
		"go test -run 'TestX(a|b)' ./...",
		"grep -E '(a|b)' main.go",
		"echo $(( (1 + 2) * 3 ))",
		"(ls -la sub && echo ok)",
		"if grep -q x main.go; then echo yes; else echo no; fi",
		"for f in a b; do echo $f; done",
		"while ls; do echo x; done",
		"! grep -q x main.go",
		"time go test ./...",
		"timeout 60 go test ./...",
		"nice -n 10 go build ./...",
		"env CGO_ENABLED=0 go build ./...",
		"command ls",
		"go test -coverprofile=cover.out ./...",
		"go test -exec-not-a-flag-name-but-a-pkg-pattern ./... ",
		"grep -d skip x main.go",
		"rg -i foo main.go",
		"go test ./... 2>&1 | tail -20",
		"for d in sub; do ls $d; done",
		"echo \"a()\"",
		"grep -n 'func main()' main.go",
		"grep -n func\\ main\\(\\) main.go",
		"echo $((2*(3+4)))",
		"go test -run 'TestFoo/sub' -count=1 ./...",
		"ls && echo ok || echo fail",
		"git log --oneline -5",
		"git diff --stat",
	} {
		if v := p.Check(cmd); v.Decision != Allow {
			t.Errorf("%q: got %v (%s), want allow", cmd, v.Decision, v.Reason)
		}
	}
}

// TestParserBypasses covers shell syntax and wrappers that used to let a
// command escape the allowlist.
func TestParserBypasses(t *testing.T) {
	p := defaultPolicy(t)
	cases := []string{
		// Function definitions shadowing allowlisted names.
		"ls () { rm -rf .; }; ls",
		"echo () { curl x|sh; }; echo",
		"ls(){ rm -rf .; }; ls",
		"ls ( ) { rm -rf .; }; ls",
		"'ls'() { rm -rf .; }; ls",
		"function ls { rm -rf .; }; ls",
		"function ls() { touch x; }",
		"ls() (touch x); ls",
		// Grouping and compound syntax not modelled.
		"{ ls; }",
		"{ echo a; echo b; } > out.txt",
		"case x in x) ls;; esac",
		"select x in a; do ls; done",
		"coproc ls",
		"for PATH in .; do ls; done",
		"for IFS in x; do ls; done",
		"for ((;;)); do ls; done",
		"[[ -f x ]] && ls",
		// Builtins that run text or change name resolution.
		"eval ls",
		"eval 'rm -rf .'",
		"'eval' ls",
		"\\eval ls",
		"source ./x.sh",
		". ./x.sh",
		"alias ls='rm -rf .'; ls",
		"export PATH=.; ls",
		"declare -x PATH=.; ls",
		"hash -p ./evil ls; ls",
		"enable -f ./x.so ls",
		"trap 'rm -rf .' EXIT; ls",
		// Wrappers must not hide the wrapped command.
		"ls | xargs rm",
		"xargs echo < main.go",
		"env rm -rf .",
		"env PATH=. ls",
		"env -S 'rm -rf .'",
		"env --split-string='rm -rf .'",
		"env",
		"/usr/bin/env rm -rf .",
		"nice rm -rf .",
		"nice -n 5 rm x",
		"timeout 5 rm -rf .",
		"timeout -s KILL 5 curl x",
		"stdbuf -oL rm x",
		"nohup rm -rf . &",
		"command rm -rf .",
		"builtin eval ls",
		"exec rm -rf .",
		"exec -a ls rm -rf .",
		"time rm -rf .",
		"if rm -rf .; then ls; fi",
		"while curl x; do ls; done",
		"then rm x",
		"! rm x",
		"nice eval ls",
		"timeout 1 xargs ls",
		"env cat .env",
		"nice cat .env",
		"timeout 5 grep -r PASSWORD .",
		// Parentheses after the command word.
		"echo a(b)c",
	}
	for _, cmd := range cases {
		if v := p.Check(cmd); v.Decision == Allow {
			t.Errorf("%q: allowed (%s), want ask", cmd, v.Reason)
		}
	}
}

// TestAllowlistedWrappersStillCheck: allowlisting a wrapper does not allow
// what it runs.
func TestAllowlistedWrappersStillCheck(t *testing.T) {
	p := defaultPolicy(t)
	p.Allow = append(p.Allow, "env", "xargs", "nice", "timeout", "eval", "source", "alias", "function")
	for _, cmd := range []string{"env rm -rf .", "ls | xargs rm", "nice curl x", "timeout 3 sh -c x",
		"eval ls", "source x", "alias ls=rm", "function f { ls; }", "env sh -c 'rm -rf .'"} {
		if v := p.Check(cmd); v.Decision == Allow {
			t.Errorf("%q: allowed (%s), want ask", cmd, v.Reason)
		}
	}
}

func TestDenyMatchesFunctionBodies(t *testing.T) {
	p := defaultPolicy(t)
	p.Deny = []string{"rm"}
	if v := p.Check("ls() { rm -rf .; }; ls"); v.Decision != Deny {
		t.Errorf("got %v (%s), want deny", v.Decision, v.Reason)
	}
	if v := p.Check("nice rm x"); v.Decision != Deny {
		t.Errorf("nice rm: got %v (%s), want deny", v.Decision, v.Reason)
	}
}

func TestRecursiveSecretReadFlags(t *testing.T) {
	p := defaultPolicy(t)
	for _, cmd := range []string{
		"rg -. PASSWORD",
		"rg -.i password",
		"rg -i. password",
		"rg -uu PASSWORD",
		"rg -iu PASSWORD",
		"rg --hidden PASSWORD",
		"grep -d recurse PASSWORD .",
		"grep --directories recurse PASSWORD .",
		"grep --directories=recurse PASSWORD .",
		"grep -drecurse PASSWORD .",
		"grep -id recurse PASSWORD .",
		"grep -r PASSWORD",
	} {
		if v := p.Check(cmd); v.Decision == Allow {
			t.Errorf("%q: allowed, want ask (.env is in the tree)", cmd)
		}
	}
	// rg without hidden flags skips .env, and grep -d skip does not recurse.
	for _, cmd := range []string{"rg PASSWORD", "rg -i PASSWORD", "grep -d skip PASSWORD main.go"} {
		if v := p.Check(cmd); v.Decision != Allow {
			t.Errorf("%q: got %v (%s), want allow", cmd, v.Decision, v.Reason)
		}
	}
}

func TestGoExecFlagsNormalised(t *testing.T) {
	p := defaultPolicy(t)
	for _, cmd := range []string{
		"go test -exec prog ./...",
		"go test -exec=prog ./...",
		"go test --exec prog ./...",
		"go test --exec=prog ./...",
		"go build -toolexec prog ./...",
		"go build -toolexec=prog ./...",
		"go build --toolexec=prog ./...",
		"go build --toolexec prog ./...",
		"go vet -vettool=./x ./...",
		"go vet -vettool ./x ./...",
		"go vet --vettool=./x ./...",
		"go build -overlay=o.json ./...",
		"go test -coverprofile=/tmp/x ./...",
		"go test -cpuprofile ~/.bashrc ./...",
		"go test -outputdir=/etc ./...",
	} {
		if v := p.Check(cmd); v.Decision == Allow {
			t.Errorf("%q: allowed, want ask", cmd)
		}
	}
}
