package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"reppu/internal/config"
	"reppu/internal/modes"
)

const modeUsage = `Usage:
  reppu mode add FILE|URL [-n NAME] [-y] [--replace]
                          install a mode file (shows what it can do first)
  reppu mode check FILE...
                          check mode files without installing them
  reppu mode list         list the installed modes

  -n, --name NAME   install under this name (default: from the file name)
  -y, --yes         do not ask before installing
  --replace         replace a mode with the same name (asked otherwise)
`

// modeMain runs "reppu mode ...". in answers the install question.
func modeMain(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, modeUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	paths := config.DefaultPaths()
	dir := func() (string, error) {
		cfg, _, err := config.Load(filepath.Join(paths.ConfigDir, "config.json"), "")
		if err != nil {
			return "", err
		}
		return modes.Dir(cfg.ModesDir, paths.ConfigDir), nil
	}
	switch args[0] {
	case "check":
		return modeCheck(args[1:], out, errOut)
	case "list":
		d, err := dir()
		if err != nil {
			fmt.Fprintln(errOut, "reppu:", err)
			return 1
		}
		set, warns := modes.Load(d)
		for _, n := range set.Names() {
			m := set.Get(n)
			kind := "steps"
			if m.Agent {
				kind = "agent"
			}
			fmt.Fprintf(out, "  %-14s %-6s %s\n", n, kind, m.Description)
		}
		for _, w := range warns {
			fmt.Fprintln(errOut, "reppu: warning:", w)
		}
		fmt.Fprintln(out, "  files:", d)
		return 0
	case "add":
		d, err := dir()
		if err != nil {
			fmt.Fprintln(errOut, "reppu:", err)
			return 1
		}
		return modeAdd(args[1:], d, in, out, errOut)
	}
	fmt.Fprintf(errOut, "reppu: unknown mode command %q\n\n%s", args[0], modeUsage)
	return 2
}

// modeCheck loads each file as Reppu would and reports the result.
func modeCheck(files []string, out, errOut io.Writer) int {
	if len(files) == 0 {
		fmt.Fprint(errOut, "reppu: mode check needs a file\n\n"+modeUsage)
		return 2
	}
	code := 0
	for _, f := range files {
		data, name, err := modes.Fetch(context.Background(), f)
		if err == nil {
			err = modes.CheckName(name)
		}
		var m *modes.Mode
		if err == nil {
			m, err = modes.Parse(name, data)
		}
		if err != nil {
			fmt.Fprintf(errOut, "✗ %s: %v\n", f, err)
			code = 1
			continue
		}
		fmt.Fprintf(out, "✓ %s: mode %s, %d commands\n", f, m.Name, len(m.Commands))
	}
	return code
}

func modeAdd(args []string, dir string, in io.Reader, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("mode add", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var name string
	var yes, replace bool
	fs.StringVar(&name, "name", "", "")
	fs.StringVar(&name, "n", "", "")
	fs.BoolVar(&yes, "yes", false, "")
	fs.BoolVar(&yes, "y", false, "")
	fs.BoolVar(&replace, "replace", false, "")
	if err := parseInterspersed(fs, args); err != nil {
		fmt.Fprintf(errOut, "reppu: %v\n\n%s", err, modeUsage)
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprint(errOut, "reppu: mode add needs one file or URL\n\n"+modeUsage)
		return 2
	}
	src := fs.Arg(0)
	data, guess, err := modes.Fetch(context.Background(), src)
	if err != nil {
		fmt.Fprintln(errOut, "reppu:", err)
		return 1
	}
	if name == "" {
		name = guess
	}
	if err := modes.CheckName(name); err != nil {
		fmt.Fprintf(errOut, "reppu: %v (choose one with --name)\n", err)
		return 1
	}
	m, err := modes.Parse(name, data)
	if err != nil {
		fmt.Fprintf(errOut, "reppu: %s does not load: %v\n", src, err)
		return 1
	}
	for _, l := range modes.Summary(m) {
		fmt.Fprintln(out, l)
	}
	dst := filepath.Join(dir, name+modes.Suffix)
	exists := false
	if _, err := os.Lstat(dst); err == nil {
		exists = true
	}
	r := bufio.NewReader(in)
	if exists && !replace {
		if yes {
			fmt.Fprintf(errOut, "reppu: %s exists (use --replace, or --name for another name)\n", dst)
			return 1
		}
		if !ask(r, out, fmt.Sprintf("a mode %q exists: replace it?", name)) {
			fmt.Fprintln(out, "nothing installed")
			return 1
		}
		replace = true
	} else if !yes && !ask(r, out, "install it as "+dst+"?") {
		fmt.Fprintln(out, "nothing installed")
		return 1
	}
	if _, err := modes.Add(dir, name, data, replace); err != nil {
		fmt.Fprintln(errOut, "reppu:", err)
		return 1
	}
	fmt.Fprintf(out, "installed %s (in Reppu: /mode %s, or Tab)\n", dst, name)
	return 0
}

// ask reads a y/n answer; anything but y is no.
func ask(r *bufio.Reader, out io.Writer, q string) bool {
	fmt.Fprint(out, q+" [y/N] ")
	line, _ := r.ReadString('\n')
	return strings.EqualFold(strings.TrimSpace(line), "y") || strings.EqualFold(strings.TrimSpace(line), "yes")
}
