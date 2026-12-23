// Package build compiles generated modules for any target and packs wheels.
package build

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Target is a platform a module can be built for.
type Target struct {
	OS, Arch, Libc string
	Zig            string // zig target triple
	Wheel          string // wheel platform tag
	Note           string // why the target needs -experimental and is not part of "all"
}

const musl = "experimental: importing the module fails on current Alpine, because musl refuses to load Go's thread-local storage model"

var Targets = []Target{
	{"linux", "amd64", "gnu", "x86_64-linux-gnu.2.17", "manylinux_2_17_x86_64", ""},
	{"linux", "arm64", "gnu", "aarch64-linux-gnu.2.17", "manylinux_2_17_aarch64", ""},
	{"linux", "amd64", "musl", "x86_64-linux-musl", "musllinux_1_2_x86_64", musl},
	{"linux", "arm64", "musl", "aarch64-linux-musl", "musllinux_1_2_aarch64", musl},
	{"darwin", "amd64", "", "x86_64-macos.12.0", "macosx_12_0_x86_64", ""},
	{"darwin", "arm64", "", "aarch64-macos.12.0", "macosx_12_0_arm64", ""},
	{"windows", "amd64", "", "x86_64-windows-gnu", "win_amd64", ""},
	{"windows", "arm64", "", "aarch64-windows-gnu", "win_arm64", ""},
}

func (t Target) String() string {
	s := t.OS + "/" + t.Arch
	if t.Libc == "musl" {
		s += "/musl"
	}
	return s
}

// Host returns the target nanogopy is running on.
func Host() (Target, error) {
	libc := ""
	if runtime.GOOS == "linux" {
		libc = "gnu"
		if m, _ := filepath.Glob("/lib/ld-musl-*"); len(m) > 0 {
			if g, _ := filepath.Glob("/lib*/ld-linux-*"); len(g) == 0 {
				libc = "musl"
			}
		}
	}
	for _, t := range Targets {
		if t.OS == runtime.GOOS && t.Arch == runtime.GOARCH && t.Libc == libc {
			return t, nil
		}
	}
	return Target{}, fmt.Errorf("%s/%s is not a supported target", runtime.GOOS, runtime.GOARCH)
}

// ParseTargets reads a comma-separated list; "all" and "host" are accepted.
func ParseTargets(s string) ([]Target, error) {
	var out []Target
	seen := map[string]bool{}
	add := func(t Target) {
		if !seen[t.String()] {
			seen[t.String()] = true
			out = append(out, t)
		}
	}
	for _, name := range strings.Split(s, ",") {
		name = strings.TrimSpace(name)
		if name == "" || name == "host" {
			t, err := Host()
			if err != nil {
				return nil, err
			}
			add(t)
			continue
		}
		found := false
		for _, t := range Targets {
			if name == "all" && t.Note == "" || name == t.String() {
				add(t)
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("unknown target %q; run \"nanogopy targets\" for the list", name)
		}
	}
	return out, nil
}

// CheckTargets rejects targets whose modules are known not to work.
func CheckTargets(list []Target) error {
	for _, t := range list {
		if t.Note != "" {
			return fmt.Errorf("%s is %s; use -experimental to build it anyway", t, t.Note)
		}
	}
	return nil
}

// zig returns the command that runs zig, or nil.
func zig() []string {
	if z := os.Getenv("NANOGOPY_ZIG"); z != "" {
		return strings.Fields(z)
	}
	if p, err := exec.LookPath("zig"); err == nil {
		return []string{p}
	}
	for _, py := range []string{"python3", "python"} {
		if p, err := exec.LookPath(py); err == nil && exec.Command(p, "-c", "import ziglang").Run() == nil {
			return []string{p, "-m", "ziglang"}
		}
	}
	return nil
}

// madeBy reports whether the C compiler cc makes code for t's processor. On
// Windows on ARM, for example, gcc is often one for x86.
func (t Target) madeBy(cc string) bool {
	if t.OS == "darwin" {
		return true // Go selects the processor with -arch
	}
	out, err := exec.Command(cc, "-dumpmachine").Output()
	return err != nil || !otherArch(t.Arch, string(out))
}

// otherArch reports whether a compiler's target, such as x86_64-w64-mingw32,
// has a processor that is known not to be arch.
func otherArch(arch, triple string) bool {
	cpu, _, _ := strings.Cut(strings.TrimSpace(triple), "-")
	is, ok := map[string]string{"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64", "i686": "386"}[cpu]
	return ok && is != arch
}

// Compiler returns the C compiler command for t, in the form $CC expects.
// With portable set, the host's own compiler is only a last resort, because
// it would tie the result to the host's C library version.
func (t Target) Compiler(portable bool, stubDir, sdk string) (cc string, usesZig bool, err error) {
	key := "NANOGOPY_CC_" + t.OS + "_" + t.Arch
	if t.Libc == "musl" {
		key += "_musl"
	}
	if v := os.Getenv(key); v != "" {
		return v, false, nil
	}
	host, _ := Host()
	native := host == t
	system := func() string {
		if v := os.Getenv("CC"); v != "" {
			return v
		}
		for _, c := range []string{"cc", "gcc", "clang"} {
			if _, err := exec.LookPath(c); err == nil && t.madeBy(c) {
				return c
			}
		}
		return ""
	}
	if native && !portable {
		if c := system(); c != "" {
			return c, false, nil
		}
	}
	z := zig()
	if z == nil {
		return "", false, fmt.Errorf("building for %s needs zig as the C compiler: run \"pip install ziglang\", "+
			"install zig, or set %s to a suitable compiler", t, key)
	}
	args := append(z, "cc", "-target", t.Zig)
	if t.OS == "darwin" {
		if sdk != "" {
			args = append(args, "-isysroot", sdk, "-F"+filepath.Join(sdk, "System/Library/Frameworks"),
				"-L"+filepath.Join(sdk, "usr/lib"), "-I"+filepath.Join(sdk, "usr/include"))
		} else {
			args = append(args, "-F"+stubDir, "-L"+stubDir)
		}
	}
	for i, a := range args {
		if strings.ContainsAny(a, " \t") {
			args[i] = "'" + a + "'"
		}
	}
	return strings.Join(args, " "), true, nil
}
