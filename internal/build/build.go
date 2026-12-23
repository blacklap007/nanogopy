package build

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/blacklap007/nanogopy/internal/bind"
	"github.com/blacklap007/nanogopy/internal/rt"
)

type Options struct {
	bind.Options
	SDK      string // macOS SDK; optional
	Portable bool   // build for distribution rather than this machine
	Keep     bool   // keep the generated sources
	Jobs     int    // limit for concurrent compile steps; 0 is Go's default
}

var cleanup struct {
	sync.Mutex
	dirs map[string]func()
}

// removeLater registers dir for Cleanup and returns a function deleting it now.
func removeLater(dir string) func() { return cleanLater(dir, func() { os.RemoveAll(dir) }) }

func cleanLater(name string, clean func()) func() {
	cleanup.Lock()
	defer cleanup.Unlock()
	if cleanup.dirs == nil {
		cleanup.dirs = map[string]func(){}
	}
	cleanup.dirs[name] = clean
	return func() {
		clean()
		cleanup.Lock()
		defer cleanup.Unlock()
		delete(cleanup.dirs, name)
	}
}

// Cleanup removes temporary directories of running builds, for use when the
// process is interrupted.
func Cleanup() {
	cleanup.Lock()
	defer cleanup.Unlock()
	for _, clean := range cleanup.dirs {
		clean()
	}
}

// buildDir is where the go command believes the generated sources are. Its name
// is part of the package path, so it ends up in the binary and must not vary.
const buildDir = ".nanogopy"

// shareBuildDir creates buildDir in root and returns a function that removes it
// unless another build, maybe in another process, still needs it. The directory
// has only one marker file per build, which the go command ignores.
func shareBuildDir(root string) (func(), error) {
	dir := filepath.Join(root, buildDir)
	for try := 0; ; try++ {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		f, err := os.CreateTemp(dir, ".in-use-")
		if errors.Is(err, fs.ErrNotExist) && try < 100 {
			continue // another build has just removed the directory
		}
		if err != nil {
			return nil, err
		}
		f.Close()
		return cleanLater(f.Name(), func() {
			os.Remove(f.Name())
			os.Remove(dir) // fails if it is not empty
		}), nil
	}
}

// Artifact is a compiled module with its type stubs.
type Artifact struct {
	Module *bind.Module
	Target Target
	Binary []byte
	Stubs  map[string]string
	Kept   string // directory with generated sources, if requested
}

// Build generates and compiles the module for one target.
func Build(opts Options, t Target) (*Artifact, error) {
	tmp, err := os.MkdirTemp("", "nanogopy-")
	if err != nil {
		return nil, err
	}
	defer removeLater(tmp)()
	stubDir := filepath.Join(tmp, "stubs")
	if t.OS == "darwin" && opts.SDK == "" {
		if err := writeDarwinStubs(stubDir); err != nil {
			return nil, fmt.Errorf("creating macOS link stubs: %w", err)
		}
	}
	cc, usesZig, err := t.Compiler(opts.Portable, stubDir, opts.SDK)
	if err != nil {
		return nil, err
	}
	env := append(os.Environ(), "GOOS="+t.OS, "GOARCH="+t.Arch, "CGO_ENABLED=1", "CC="+cc)
	if usesZig {
		// Go's default -g output is large and stripped below anyway.
		env = append(env, "CGO_CFLAGS="+strings.TrimSpace(os.Getenv("CGO_CFLAGS")+" -O2 -g0"),
			// zig ignores -s if -g follows, and would add paths of this computer.
			"CGO_LDFLAGS="+strings.TrimSpace(os.Getenv("CGO_LDFLAGS")+" -O2 -g0"))
	} else if t.OS == "windows" && os.Getenv("CGO_LDFLAGS") == "" {
		// With Go's default, -O2 -g, clang makes Microsoft's linker add the path of
		// a debug file in a temporary directory. For that, -g0 is as bad as -g.
		env = append(env, "CGO_LDFLAGS=-O2")
	}
	opts.Env = env
	m, err := bind.Load(opts.Options)
	if err != nil {
		return nil, err
	}
	gen, err := m.Generate()
	if err != nil {
		return nil, err
	}
	root := m.RootDir
	if root == "" { // binding a dependency: build inside the current module
		if root, err = mainModuleDir(opts.Dir, env); err != nil {
			return nil, err
		}
	}
	// The package must be inside the module so that go.mod, vendoring and internal
	// packages apply. Go ignores dot-directories. An overlay adds the sources, so
	// that builds running at the same time can use the same package path.
	done, err := shareBuildDir(root)
	if err != nil {
		return nil, err
	}
	defer done()
	a := &Artifact{Module: m, Target: t, Stubs: gen.Stubs}
	src := filepath.Join(tmp, "src")
	if opts.Keep {
		if src, err = os.MkdirTemp(root, ".nanogopy-"); err != nil {
			return nil, err
		}
		a.Kept = src
	} else if err := os.Mkdir(src, 0o755); err != nil {
		return nil, err
	}
	replace := map[string]string{}
	files := rt.Files(m.UsesPy)
	files["ngp_gen.go"], files["ngp_gen.h"] = gen.Go, gen.C
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(src, name), []byte(text), 0o644); err != nil {
			return nil, err
		}
		replace[filepath.Join(root, buildDir, name)] = filepath.Join(src, name)
	}
	overlay, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return nil, err
	}
	overlayFile := filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(overlayFile, overlay, 0o644); err != nil {
		return nil, err
	}

	bin := filepath.Join(tmp, m.Name+".bin")
	// The same sources should give the same binary. So leave out the state of the
	// Git repository, and Go's build ID, which depends on the compiler's path.
	args := []string{"build", "-buildmode=c-shared", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=",
		"-overlay", overlayFile, "-o", bin}
	if opts.Jobs > 0 {
		args = append(args, fmt.Sprintf("-p=%d", opts.Jobs))
	}
	if opts.Tags != "" {
		args = append(args, "-tags="+opts.Tags)
	}
	cmd := exec.Command("go", append(args, "./"+buildDir)...)
	// With PWD, the go command keeps symbolic links in root, as the overlay does.
	cmd.Dir, cmd.Env = root, append(env, "PWD="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("go build for %s failed: %w\n%s", t, err, bytes.TrimSpace(out))
	}
	if a.Binary, err = os.ReadFile(bin); err != nil {
		return nil, err
	}
	switch {
	case t.OS == "windows":
		err = stableDLL(a.Binary)
	case t.OS == "darwin" && usesZig:
		err = stableDylib(a.Binary)
	}
	return a, err
}

func mainModuleDir(dir string, env []string) (string, error) {
	cmd := exec.Command("go", "env", "GOMOD")
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	mod := strings.TrimSpace(string(out))
	if mod == "" || mod == os.DevNull {
		return "", errors.New("run nanogopy inside a Go module")
	}
	return filepath.Dir(mod), nil
}

// Suffix is the extension-module file suffix. The free-threaded suffix is also
// recognized by Python 3.15+ with the GIL, but not by older versions.
func (t Target) Suffix(freethreaded bool) string {
	switch {
	case t.OS == "windows":
		return ".pyd"
	case freethreaded:
		return ".abi3t.so"
	}
	return ".abi3.so"
}

// WriteInPlace writes the module and its stubs to dir for local use.
func (a *Artifact) WriteInPlace(dir string, freethreaded bool) ([]string, error) {
	name := a.Module.Name
	files := map[string][]byte{name + a.Target.Suffix(freethreaded): a.Binary}
	if len(a.Stubs) == 1 {
		files[name+".pyi"] = []byte(a.Stubs[""])
	} else {
		for sub, text := range a.Stubs {
			if sub == "" {
				sub = "__init__"
			}
			files[filepath.Join(name+"-stubs", sub+".pyi")] = []byte(text)
		}
	}
	var out []string
	for f, data := range files {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, err
		}
		// Replace rather than overwrite: a running Python may have it mapped.
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, data, 0o755); err != nil {
			return nil, err
		}
		if err := os.Rename(tmp, p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}
