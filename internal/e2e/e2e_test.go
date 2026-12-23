// Package e2e builds real wheels and runs the Python test suite on them.
//
// By default it uses python3 from $PATH. To test more interpreters, set
// NANOGOPY_PYTHONS to lines of "target[+t] = command", where +t selects the
// free-threaded wheel. The command may include an emulator:
//
//	linux/amd64    = /opt/python3.14/bin/python3
//	linux/amd64+t  = /opt/python3.15t/bin/python3
//	linux/arm64    = qemu-aarch64 /opt/arm64/bin/python3
//	windows/amd64  = wine C:\python\python.exe
//
// Tests for trio and uvloop run if those are installed or in PYTHONPATH.
//
// NANOGOPY_TORTURE=20 also runs each scenario of tests/torture for 20 seconds.
package e2e

import (
	"archive/zip"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blacklap007/nanogopy/internal/bind"
	"github.com/blacklap007/nanogopy/internal/build"
)

type built struct {
	once sync.Once
	art  *build.Artifact
	err  error
}

func unzip(t *testing.T, wheel, dir string) {
	t.Helper()
	z, err := zip.OpenReader(wheel)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	for _, f := range z.File {
		p := filepath.Join(dir, f.Name)
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(p), 0o755)
		}
		if err == nil {
			err = os.WriteFile(p, b, 0o755)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// The same sources give the same wheel, wherever and whenever they are built.
func TestReproducible(t *testing.T) {
	files := map[string]string{
		"go.mod":   "module example.com/x\n\ngo 1.21\n",
		"a/a.go":   "package a\n\nfunc Add(x, y int) int { return x + y }\n",
		"a/b.go":   "package a\n\ntype T struct{ X int }\n",
		"b/b.go":   "package b\n\nfunc Up(s string) string { return s }\n",
		"c/c.go":   "package c\n\nfunc F() {}\n",
		"READ.txt": "",
	}
	targets, err := build.ParseTargets("host")
	if err != nil {
		t.Skip(err)
	}
	if zigged, err := build.ParseTargets("darwin/arm64,windows/amd64,windows/arm64"); err == nil && os.Getenv("NANOGOPY_ZIG") != "" {
		for _, z := range zigged {
			if z != targets[0] {
				targets = append(targets, z)
			}
		}
	}
	const copies = 4
	sums, wheels := make([][]string, len(targets)), make([][][]byte, len(targets))
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i := range copies {
		root := filepath.Join(t.TempDir(), strings.Repeat("long", i)+"dir")
		for name, text := range files {
			p := filepath.Join(root, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		dir := root
		switch i {
		case 1: // a Git repository, with a change
			for _, a := range [][]string{{"init", "-q"}, {"add", "go.mod"}, {"-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-qm", "x"}} {
				cmd := exec.Command("git", a...)
				cmd.Dir = root
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Logf("git %v: %v %s", a, err, out)
				}
			}
		case 2: // a symbolic link
			if err := os.Symlink(root, root+"-link"); err == nil {
				dir = root + "-link"
			}
		}
		for j, target := range targets {
			// Two builds at the same time in the same directory.
			for k := range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					a, err := build.Build(build.Options{Options: bind.Options{
						Name: "x", Dir: dir, Patterns: []string{"./a", "./b", "./c"}}, Portable: j > 0, Jobs: 2}, target)
					if err != nil {
						t.Errorf("%s, copy %d.%d: %v", target, i, k, err)
						return
					}
					w, err := a.WriteWheel(filepath.Join(root, "dist", fmt.Sprint(k)), build.Meta{Name: "x", Version: "1"}, false)
					if err != nil {
						t.Error(err)
						return
					}
					b, err := os.ReadFile(w)
					if err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					defer mu.Unlock()
					sums[j] = append(sums[j], fmt.Sprintf("%x", sha256.Sum256(b)))
					wheels[j] = append(wheels[j], b)
				}()
			}
		}
		wg.Wait()
		if _, err := os.Stat(filepath.Join(root, ".nanogopy")); err == nil {
			t.Error("the build directory is still there")
		}
	}
	for j, target := range targets {
		if s := slices.Compact(slices.Clone(sums[j])); len(s) != 1 {
			t.Errorf("%s: different wheels: %v", target, sums[j])
			for _, w := range wheels[j][1:] {
				if d := wheelDiff(wheels[j][0], w); d != "" {
					t.Logf("%s: %s", target, d)
					break
				}
			}
		}
	}
}

func TestPython(t *testing.T) {
	run(t, "kitchen", []string{"./examples/kitchen", "./examples/kitchen/shapes", "./examples/feed", "./examples/aio"}, "tests/test_kitchen.py")
	run(t, "kitchen", []string{"./examples/kitchen", "./examples/aio"}, "tests/test_async.py")
}

// TestLayout has a package at the top level under another name, and none there.
func TestLayout(t *testing.T) {
	run(t, "layout", []string{"./tests/layout/extra", "./tests/layout/core", "./tests/layout/parts"}, "tests/test_layout.py", "root")
	run(t, "plain", []string{"./tests/layout/plain", "./tests/layout/extra"}, "tests/test_layout.py", "none")
}

func TestTorture(t *testing.T) {
	seconds := os.Getenv("NANOGOPY_TORTURE")
	if seconds == "" {
		t.Skip("NANOGOPY_TORTURE is not set")
	}
	run(t, "torture", []string{"./tests/torture"}, "tests/torture/run_torture.py", "seconds="+seconds)
}

// run builds a wheel of the packages and runs the script next to it.
func run(t *testing.T, module string, pkgs []string, script string, args ...string) {
	config := os.Getenv("NANOGOPY_PYTHONS")
	portable := config != ""
	if config == "" {
		py, err := exec.LookPath("python3")
		if err != nil {
			t.Skip("python3 not found")
		}
		config = "host = " + py
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cache := map[string]*built{}
	for _, line := range strings.Split(config, "\n") {
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		name, cmdline, _ := strings.Cut(line, "=")
		name, free := strings.CutSuffix(strings.TrimSpace(name), "+t")
		targets, err := build.ParseTargets(name)
		if err != nil {
			t.Fatal(err)
		}
		if cache[name] == nil {
			cache[name] = new(built)
		}
		b, cmd := cache[name], strings.Fields(cmdline)
		t.Run(name+"/"+filepath.Base(filepath.Dir(filepath.Dir(cmd[len(cmd)-1]))), func(t *testing.T) {
			t.Parallel()
			b.once.Do(func() {
				b.art, b.err = build.Build(build.Options{
					Portable: portable, Jobs: 4,
					Options: bind.Options{Name: module, Dir: root, Patterns: pkgs},
				}, targets[0])
			})
			if b.err != nil {
				t.Fatal(b.err)
			}
			dir := t.TempDir()
			wheel, err := b.art.WriteWheel(dir, build.Meta{Name: module, Version: "1.0"}, free)
			if err != nil {
				t.Fatal(err)
			}
			unzip(t, wheel, dir)
			src, err := os.ReadFile(filepath.Join(root, script))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, filepath.Base(script)), src, 0o644); err != nil {
				t.Fatal(err)
			}
			// Run from the wheel directory; Windows builds of Python may ignore PYTHONPATH.
			c := exec.Command(cmd[0], slices.Concat(cmd[1:], []string{filepath.Base(script)}, args)...)
			c.Dir = dir
			// The scripts give up by themselves, but a process they started may go on
			// and keep the output open.
			c.WaitDelay = 10 * time.Second
			c.Env = append(os.Environ(), "PYTHONPATH="+dir+string(os.PathListSeparator)+os.Getenv("PYTHONPATH"), "PYTHONDONTWRITEBYTECODE=1")
			out, err := c.CombinedOutput()
			t.Logf("%s", out)
			if err != nil {
				t.Error(err)
			}
		})
	}
}
