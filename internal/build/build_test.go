package build

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestOtherArch(t *testing.T) {
	for _, c := range []struct {
		arch, triple string
		other        bool
	}{
		{"arm64", "x86_64-w64-mingw32\r\n", true},
		{"arm64", "i686-w64-mingw32\n", true},
		{"arm64", "aarch64-w64-windows-gnu\n", false},
		{"amd64", "x86_64-linux-gnu\n", false},
		{"amd64", "aarch64-redhat-linux\n", true},
		{"amd64", "", false}, // unknown: let it try
		{"amd64", "something-else", false},
	} {
		if got := otherArch(c.arch, c.triple); got != c.other {
			t.Errorf("otherArch(%q, %q) = %v", c.arch, c.triple, got)
		}
	}
}

// A compiler for another processor must not be used just because it is there.
func TestForeignCompiler(t *testing.T) {
	host, err := Host()
	if err != nil || host.OS == "darwin" || runtime.GOOS == "windows" {
		t.Skip("needs a shell script as compiler")
	}
	dir := t.TempDir()
	put := func(cpu string) {
		text := "#!/bin/sh\necho " + cpu + "-linux-gnu\n"
		for _, name := range []string{"cc", "gcc", "clang"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("PATH", dir)
	t.Setenv("CC", "")
	t.Setenv("NANOGOPY_ZIG", "myzig")
	own, foreign := "x86_64", "aarch64"
	if host.Arch == "arm64" {
		own, foreign = foreign, own
	}
	put(own)
	if cc, zig, err := host.Compiler(false, "", ""); err != nil || zig || cc != "cc" {
		t.Errorf("own processor: %q %v %v", cc, zig, err)
	}
	put(foreign)
	if cc, zig, err := host.Compiler(false, "", ""); err != nil || !zig || !strings.HasPrefix(cc, "myzig cc") {
		t.Errorf("other processor: %q %v %v", cc, zig, err)
	}
}

func TestParseTargets(t *testing.T) {
	all, err := ParseTargets("all")
	if err != nil || len(all) != len(Targets)-2 {
		t.Fatal(len(all), err)
	}
	two, err := ParseTargets("linux/amd64, windows/arm64,linux/amd64")
	if err != nil || len(two) != 2 {
		t.Fatal(two, err)
	}
	if _, err := ParseTargets("plan9/amd64"); err == nil {
		t.Error("unknown target accepted")
	}
	if err := CheckTargets(all); err != nil {
		t.Error(err)
	}
	for _, name := range []string{"linux/amd64/musl", "linux/amd64,linux/arm64/musl"} {
		list, err := ParseTargets(name)
		if err != nil {
			t.Fatal(err)
		}
		if CheckTargets(list) == nil {
			t.Errorf("%s accepted without -experimental", name)
		}
	}
}

func TestMeta(t *testing.T) {
	for v, ok := range map[string]bool{"1.0": true, "1.2.3rc1": true, "2!1.0.post1.dev2+ab.1": true, "": false, "v1": false, "1.0-1": false, "1\n": false} {
		if err := (Meta{Name: "a-b", Version: v}).Check(); (err == nil) != ok {
			t.Errorf("version %q: %v", v, err)
		}
	}
	for n, ok := range map[string]bool{"a": true, "a.b_c-d": true, "-a": false, "a/b": false} {
		if err := (Meta{Name: n, Version: "1"}).Check(); (err == nil) != ok {
			t.Errorf("name %q: %v", n, err)
		}
	}
}
