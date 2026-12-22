// Command nanogopy builds Python extension modules from Go packages.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"sync"
	"syscall"

	"github.com/blacklap007/nanogopy/internal/bind"
	"github.com/blacklap007/nanogopy/internal/build"
)

const usage = `nanogopy builds Python extension modules from Go packages.

Usage:
  nanogopy build [flags] [packages]   build a module for local use
  nanogopy wheel [flags] [packages]   build wheels, for one or many platforms
  nanogopy targets                    list supported platforms

Run "nanogopy build -h" or "nanogopy wheel -h" for the flags.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-interrupt
		build.Cleanup()
		os.Exit(130)
	}()
	var err error
	switch cmd := os.Args[1]; cmd {
	case "build", "wheel":
		err = run(cmd, os.Args[2:])
	case "targets":
		for _, t := range build.Targets {
			fmt.Printf("%-18s %-24s %s\n", t, t.Wheel, t.Note)
		}
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "nanogopy:", err)
		os.Exit(1)
	}
}

func run(cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	var (
		opts    build.Options
		names   = fs.String("names", "snake", "Python naming style: snake or go")
		strict  = fs.Bool("strict", false, "fail if an exported identifier cannot be bound")
		quiet   = fs.Bool("q", false, "do not list warnings and identifiers that were skipped")
		free    = fs.Bool("freethreaded", false, "support free-threaded Python 3.15+")
		broken  = fs.Bool("experimental", false, "allow targets whose modules are known not to work (musl)")
		meta    build.Meta
		out     string
		targets string
	)
	fs.StringVar(&opts.Name, "name", "", "Python module name (default: the name of the //py:root package or the first one)")
	fs.StringVar(&opts.Tags, "tags", "", "comma-separated Go build tags")
	fs.StringVar(&opts.SDK, "sdk", "", "macOS SDK, for packages using extra Apple frameworks")
	fs.BoolVar(&opts.Keep, "keep", false, "keep the generated sources")
	if cmd == "build" {
		fs.StringVar(&out, "o", ".", "output directory")
		fs.StringVar(&targets, "target", "host", "platform to build for")
	} else {
		fs.StringVar(&out, "o", "dist", "output directory")
		fs.StringVar(&targets, "target", "host", "platforms, comma-separated, or \"all\"")
		fs.StringVar(&meta.Version, "version", "", "distribution version (required)")
		fs.StringVar(&meta.Name, "dist", "", "distribution name (default: the module name)")
		fs.StringVar(&meta.Summary, "summary", "", "one-line description")
		opts.Portable = true
	}
	fs.Parse(args)
	opts.Patterns = fs.Args()
	if len(opts.Patterns) == 0 {
		opts.Patterns = []string{"."}
	}
	switch *names {
	case "snake":
	case "go":
		opts.GoNames = true
	default:
		return fmt.Errorf("-names must be snake or go, not %q", *names)
	}
	list, err := build.ParseTargets(targets)
	if err != nil {
		return err
	}
	if cmd == "build" && len(list) != 1 {
		return errors.New("build takes a single target; use \"nanogopy wheel\" for several")
	}
	if !*broken {
		if err := build.CheckTargets(list); err != nil {
			return err
		}
	}
	for _, t := range list {
		if t.Note != "" {
			fmt.Fprintf(os.Stderr, "warning: %s is %s\n", t, t.Note)
		}
	}
	if cmd == "wheel" {
		check := meta
		if check.Name == "" {
			check.Name = "x"
		}
		if check.Version == "" {
			return errors.New("wheel needs -version")
		}
		if err := check.Check(); err != nil {
			return err
		}
	}

	// Build targets in parallel, sharing the CPUs between them.
	parallel := min(len(list), 4)
	if parallel > 1 {
		opts.Jobs = max(1, runtime.NumCPU()/parallel)
	}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		errs    = make([]error, len(list))
		printed = make([][]string, len(list)) // in the order of the targets
		skipped = map[bind.Skip]bool{}
		warned  = map[string]bool{}
		sem     = make(chan struct{}, parallel)
	)
	for i, t := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			a, err := build.Build(opts, t)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				for _, s := range a.Module.Skipped {
					skipped[s] = true
				}
				for _, w := range a.Module.Warnings {
					warned[w] = true
				}
				if *strict && len(a.Module.Skipped) > 0 {
					return // reported below
				}
				printed[i], err = write(cmd, a, out, meta, *free)
			}
			if err != nil {
				errs[i] = fmt.Errorf("%s: %w", t, err)
			}
		}()
	}
	wg.Wait()
	for _, files := range printed {
		for _, f := range files {
			fmt.Println(f)
		}
	}
	var lines []string
	for s := range skipped {
		lines = append(lines, fmt.Sprintf("skipped %s: %s", s.Name, s.Reason))
	}
	sort.Strings(lines)
	if !*quiet {
		var ws []string
		for w := range warned {
			ws = append(ws, "warning: "+w)
		}
		sort.Strings(ws)
		for _, w := range ws {
			fmt.Fprintln(os.Stderr, w)
		}
	}
	if !*quiet || *strict {
		for _, l := range lines {
			fmt.Fprintln(os.Stderr, l)
		}
	}
	if *strict && len(lines) > 0 {
		errs = append(errs, fmt.Errorf("%d identifiers cannot be bound (-strict)", len(lines)))
	}
	return errors.Join(errs...)
}

// write returns the names of the files it wrote.
func write(cmd string, a *build.Artifact, out string, meta build.Meta, free bool) ([]string, error) {
	if a.Kept != "" {
		fmt.Fprintln(os.Stderr, "generated sources are in", a.Kept)
	}
	if cmd == "build" {
		files, err := a.WriteInPlace(out, free)
		sort.Strings(files)
		return files, err
	}
	if meta.Name == "" {
		meta.Name = a.Module.Name
	}
	variants := []bool{false}
	if free {
		variants = append(variants, true)
	}
	var files []string
	for _, ft := range variants {
		f, err := a.WriteWheel(out, meta, ft)
		if err != nil {
			return files, err
		}
		files = append(files, f)
	}
	return files, nil
}
