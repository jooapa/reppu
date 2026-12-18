//go:build linux

package safety

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

// Landlock syscall numbers (x86_64 and arm64 share these).
const (
	sysLandlockCreateRuleset = 444
	sysLandlockAddRule       = 445
	sysLandlockRestrictSelf  = 446

	landlockCreateRulesetVersion = 1
	landlockRulePathBeneath      = 1

	prSetNoNewPrivs = 38
	oPath           = 0x200000
)

// Filesystem access rights.
const (
	fsExecute    = 1 << 0
	fsWriteFile  = 1 << 1
	fsReadFile   = 1 << 2
	fsReadDir    = 1 << 3
	fsRemoveDir  = 1 << 4
	fsRemoveFile = 1 << 5
	fsMakeChar   = 1 << 6
	fsMakeDir    = 1 << 7
	fsMakeReg    = 1 << 8
	fsMakeSock   = 1 << 9
	fsMakeFifo   = 1 << 10
	fsMakeBlock  = 1 << 11
	fsMakeSym    = 1 << 12
	fsRefer      = 1 << 13 // ABI 2
	fsTruncate   = 1 << 14 // ABI 3
	fsIoctlDev   = 1 << 15 // ABI 5

	netBindTCP    = 1 << 0
	netConnectTCP = 1 << 1
)

// fileRights are the rights that may be granted on a non-directory.
const fileRights = fsExecute | fsWriteFile | fsReadFile | fsTruncate | fsIoctlDev

// LandlockABI returns the kernel's Landlock ABI version, or 0 if Landlock is
// unavailable.
func LandlockABI() int {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		return 0
	}
	v, _, errno := syscall.Syscall(sysLandlockCreateRuleset, 0, 0, landlockCreateRulesetVersion)
	if errno != 0 {
		return 0
	}
	return int(v)
}

func handledFS(abi int) uint64 {
	h := uint64(fsExecute | fsWriteFile | fsReadFile | fsReadDir | fsRemoveDir | fsRemoveFile |
		fsMakeChar | fsMakeDir | fsMakeReg | fsMakeSock | fsMakeFifo | fsMakeBlock | fsMakeSym)
	if abi >= 2 {
		h |= fsRefer
	}
	if abi >= 3 {
		h |= fsTruncate
	}
	if abi >= 5 {
		h |= fsIoctlDev
	}
	return h
}

// SandboxRules lists the paths a sandboxed command may use.
type SandboxRules struct {
	ReadExec  []string
	ReadWrite []string
}

// DefaultRules returns the rule set for a project root.
func DefaultRules(root string) SandboxRules {
	home, _ := os.UserHomeDir()
	h := func(p string) string { return filepath.Join(home, p) }
	r := SandboxRules{
		ReadExec: []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/etc", "/opt", "/proc", "/sys", "/dev",
			h(".local"), h("go"), h(".cache/go-build"), h(".cargo"), h(".rustup"), h(".config/go"), root},
		ReadWrite: []string{root, h(".cache/go-build"), "/dev/null", "/dev/tty", "/dev/zero", "/dev/urandom"},
	}
	// Honor relocated Go directories.
	if c := goCacheDir(); c != "" {
		r.ReadWrite = append(r.ReadWrite, c)
	}
	for _, k := range []string{"GOMODCACHE", "GOPATH", "GOROOT"} {
		for _, v := range filepath.SplitList(os.Getenv(k)) {
			if filepath.IsAbs(v) {
				r.ReadExec = append(r.ReadExec, v)
			}
		}
	}
	return r
}

func addPathRule(rulesetFD int, path string, access uint64) error {
	fd, err := syscall.Open(path, oPath|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err // missing paths are skipped by the caller
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		access &= fileRights
	}
	if access == 0 {
		return nil
	}
	// struct landlock_path_beneath_attr is packed: u64 allowed_access, s32 parent_fd.
	var attr [12]byte
	binary.LittleEndian.PutUint64(attr[0:8], access)
	binary.LittleEndian.PutUint32(attr[8:12], uint32(int32(fd)))
	_, _, errno := syscall.Syscall6(sysLandlockAddRule, uintptr(rulesetFD), landlockRulePathBeneath,
		uintptr(unsafe.Pointer(&attr[0])), 0, 0, 0)
	runtime.KeepAlive(&attr)
	if errno != 0 {
		return fmt.Errorf("landlock_add_rule %s: %w", path, errno)
	}
	return nil
}

// goCacheDir returns a relocated Go build cache (GOCACHE or
// $XDG_CACHE_HOME/go-build), or "".
func goCacheDir() string {
	if v := os.Getenv("GOCACHE"); filepath.IsAbs(v) {
		return v
	}
	if x := os.Getenv("XDG_CACHE_HOME"); filepath.IsAbs(x) {
		return filepath.Join(x, "go-build")
	}
	return ""
}

// Restrict applies Landlock rules to the current thread and its future
// children. It must be called right before exec, with the OS thread locked.
func Restrict(rules SandboxRules, allowNet bool) error {
	abi := LandlockABI()
	if abi < 1 {
		return errors.New("landlock is not available")
	}
	fs := handledFS(abi)
	// struct landlock_ruleset_attr { u64 handled_access_fs; u64 handled_access_net; }
	var attr [16]byte
	binary.LittleEndian.PutUint64(attr[0:8], fs)
	size := 8
	if abi >= 4 && !allowNet {
		binary.LittleEndian.PutUint64(attr[8:16], netBindTCP|netConnectTCP)
		size = 16
	}
	rfd, _, errno := syscall.Syscall(sysLandlockCreateRuleset, uintptr(unsafe.Pointer(&attr[0])), uintptr(size), 0)
	runtime.KeepAlive(&attr)
	if errno != 0 {
		return fmt.Errorf("landlock_create_ruleset: %w", errno)
	}
	defer syscall.Close(int(rfd))
	readExec := uint64(fsExecute | fsReadFile | fsReadDir)
	for _, p := range rules.ReadExec {
		if err := addPathRule(int(rfd), p, readExec); err != nil && !errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.EACCES) {
			return err
		}
	}
	for _, p := range rules.ReadWrite {
		if err := addPathRule(int(rfd), p, fs); err != nil && !errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.EACCES) {
			return err
		}
	}
	if _, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("prctl(NO_NEW_PRIVS): %w", errno)
	}
	if _, _, errno := syscall.Syscall(sysLandlockRestrictSelf, rfd, 0, 0); errno != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", errno)
	}
	return nil
}

// SandboxMain is the entry point of "reppu __sandbox [--net] ROOT -- PROG ARGS...".
// It restricts itself with Landlock and then execs PROG. It never returns on
// success.
func SandboxMain(args []string) int {
	allowNet := false
	if len(args) > 0 && args[0] == "--net" {
		allowNet = true
		args = args[1:]
	}
	if len(args) < 3 || args[1] != "--" {
		fmt.Fprintln(os.Stderr, "usage: reppu __sandbox [--net] ROOT -- PROG [ARGS...]")
		return 2
	}
	root, argv := args[0], args[2:]
	// Rules need existing paths; make sure a relocated Go cache exists.
	if c := goCacheDir(); c != "" {
		_ = os.MkdirAll(c, 0o700)
	}
	runtime.LockOSThread()
	rules := DefaultRules(root)
	if err := Restrict(rules, allowNet); err != nil {
		fmt.Fprintln(os.Stderr, "reppu sandbox:", err)
		return 126
	}
	prog := argv[0]
	if err := syscall.Exec(prog, argv, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "reppu sandbox: exec %s: %v\n", prog, err)
		return 127
	}
	return 0
}
