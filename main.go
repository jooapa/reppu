// Command reppu is a terminal coding and content agent for local language
// models on modest hardware.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"reppu/internal/agent"
	"reppu/internal/config"
	"reppu/internal/safety"
	"reppu/internal/term"
)

// version and commit are set by build.sh (-ldflags -X).
var (
	version = "0.1.0"
	commit  = ""
)

const usage = `reppu: Reppu, pack it with your own modes: a minimal terminal app for local AI

Usage:
  reppu                       interactive session in the current directory
  reppu "add a save button"   run one task, then stay interactive
  reppu -p "task"             run one task non-interactively and exit
                               (commands not on the allowlist are denied)
  reppu mode add FILE|URL     install a mode file (reppu mode -h: more)
  reppu mode check FILE       check a mode file without installing it
Options:
  -C DIR                use DIR as the project root
  -b, --backend NAME    use this backend (from config, or a running server
                        such as llama-8080) instead of connecting automatically
  -e, --effort LEVEL    off, low, high or xhigh for this run
  -m, --mode MODE       start in this mode: vanilla, or a mode file of your
                        own (default: config default_mode)
  -r, --resume          resume the last session of this project
  -v, --version         print the version
  -h, --help            this help

Type /help in a session for commands. Exit codes: 0 ok, 1 task failed,
2 usage error, 3 backend unreachable.
`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) > 0 && args[0] == "__sandbox" {
		return safety.SandboxMain(args[1:])
	}
	if len(args) > 0 && args[0] == "__keeper" {
		return agent.KeeperMain(args[1:])
	}
	if len(args) > 0 && args[0] == "mode" {
		return modeMain(args[1:], os.Stdin, os.Stdout, os.Stderr)
	}
	defer term.RestoreTerminal()
	fs := flag.NewFlagSet("reppu", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var (
		dir, backend, effort, mode, prompt string
		resume, showVersion, help          bool
	)
	fs.StringVar(&dir, "C", "", "")
	fs.StringVar(&backend, "backend", "", "")
	fs.StringVar(&backend, "b", "", "")
	fs.StringVar(&effort, "effort", "", "")
	fs.StringVar(&effort, "e", "", "")
	fs.StringVar(&mode, "mode", "", "")
	fs.StringVar(&mode, "m", "", "")
	fs.StringVar(&prompt, "p", "", "")
	fs.BoolVar(&resume, "resume", false, "")
	fs.BoolVar(&resume, "r", false, "")
	fs.BoolVar(&showVersion, "version", false, "")
	fs.BoolVar(&showVersion, "v", false, "")
	fs.BoolVar(&help, "help", false, "")
	fs.BoolVar(&help, "h", false, "")
	if err := parseInterspersed(fs, args); err != nil {
		fmt.Fprintf(os.Stderr, "reppu: %v\n\n%s", err, usage)
		return 2
	}
	if help {
		fmt.Print(usage)
		return 0
	}
	if showVersion {
		if commit != "" {
			fmt.Println("reppu " + version + " (" + commit + ")")
		} else {
			fmt.Println("reppu " + version)
		}
		return 0
	}
	nonInteractive := false
	for _, a := range args {
		if a == "-p" || a == "--p" || strings.HasPrefix(a, "-p=") || strings.HasPrefix(a, "--p=") {
			nonInteractive = true
		}
	}
	task := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if nonInteractive {
		if strings.TrimSpace(prompt) == "" {
			prompt = task
		} else if task != "" {
			prompt += " " + task
		}
		if strings.TrimSpace(prompt) == "" {
			fmt.Fprintln(os.Stderr, "reppu: -p needs a task")
			return 2
		}
	}
	if effort != "" {
		effort = config.NormalizeEffort(effort)
		if !config.ValidEffort(effort) {
			fmt.Fprintln(os.Stderr, "reppu: --effort must be off, low, high or xhigh")
			return 2
		}
	}
	root := dir
	if root == "" {
		var err error
		if root, err = os.Getwd(); err != nil {
			fmt.Fprintln(os.Stderr, "reppu:", err)
			return 1
		}
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		fmt.Fprintf(os.Stderr, "reppu: %s is not a directory\n", root)
		return 2
	}
	paths := config.DefaultPaths()
	absRoot, _ := filepath.Abs(root)
	cfg, warns, err := config.Load(filepath.Join(paths.ConfigDir, "config.json"), filepath.Join(absRoot, ".reppu", "config.json"))
	for _, w := range warns {
		fmt.Fprintln(os.Stderr, "reppu: warning:", w)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "reppu:", err)
		return 2
	}
	if backend != "" {
		if _, ok := cfg.Backends[backend]; !ok {
			agent.AddRunning(context.Background(), cfg) // "llama-8080" and the like
		}
		if _, ok := cfg.Backends[backend]; !ok {
			fmt.Fprintf(os.Stderr, "reppu: unknown backend %q\n", backend)
			return 2
		}
	}
	app, err := agent.NewApp(agent.Options{
		Root: root, Cfg: cfg, Paths: paths, Backend: backend, Effort: effort, Mode: mode,
		Resume: resume, NonInteractive: nonInteractive,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "reppu:", err)
		if errors.Is(err, agent.ErrUnknownMode) {
			return 2
		}
		return 1
	}
	defer app.Close()

	base, stop := context.WithCancel(context.Background())
	defer stop()
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	go func() {
		for {
			select {
			case <-base.Done():
				return
			case s := <-sigs:
				if s == syscall.SIGINT && app.Interrupt() {
					continue
				}
				// Commands run in their own process group, so they do not
				// get this signal: stop them before exiting.
				app.Shutdown(2 * time.Second)
				term.RestoreTerminal()
				app.Close()
				if s == syscall.SIGINT {
					os.Exit(130)
				}
				os.Exit(143)
			}
		}
	}()
	if nonInteractive {
		return app.RunOnce(base, prompt)
	}
	return app.Run(base, task)
}

// parseInterspersed parses flags that may appear before or after
// positional arguments.
func parseInterspersed(fs *flag.FlagSet, args []string) error {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		if rest[0] == "--" {
			positional = append(positional, rest[1:]...)
			break
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
	return fs.Parse(append([]string{"--"}, positional...))
}
