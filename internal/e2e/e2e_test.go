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
package e2e

import (
	"archive/zip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"nanogopy/internal/bind"
	"nanogopy/internal/build"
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

func TestPython(t *testing.T) {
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
					Options: bind.Options{Name: "kitchen", Dir: root, Patterns: []string{"./examples/kitchen", "./examples/kitchen/shapes"}},
				}, targets[0])
			})
			if b.err != nil {
				t.Fatal(b.err)
			}
			dir := t.TempDir()
			wheel, err := b.art.WriteWheel(dir, build.Meta{Name: "kitchen", Version: "1.0"}, free)
			if err != nil {
				t.Fatal(err)
			}
			unzip(t, wheel, dir)
			script, err := os.ReadFile(filepath.Join(root, "tests/test_kitchen.py"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "test_kitchen.py"), script, 0o644); err != nil {
				t.Fatal(err)
			}
			// Run from the wheel directory; Windows builds of Python may ignore PYTHONPATH.
			c := exec.Command(cmd[0], append(cmd[1:], "test_kitchen.py")...)
			c.Dir = dir
			c.Env = append(os.Environ(), "PYTHONPATH="+dir, "PYTHONDONTWRITEBYTECODE=1")
			out, err := c.CombinedOutput()
			t.Logf("%s", out)
			if err != nil {
				t.Error(err)
			}
		})
	}
}
