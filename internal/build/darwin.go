package build

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var dynImport = regexp.MustCompile(`(?m)^//go:cgo_import_dynamic \S+ (\S+) "([^"]+)"`)

// writeDarwinStubs creates link stubs for the system libraries the Go standard
// library uses, so that macOS targets link without Apple's SDK. The symbols are
// read from the installed Go toolchain; libSystem itself ships with zig.
func writeDarwinStubs(dir string) error {
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return err
	}
	root := filepath.Join(strings.TrimSpace(string(out)), "src")
	syms := map[string]map[string]bool{}
	for _, d := range []string{"crypto", "internal", "net", "os", "runtime", "syscall"} {
		err := filepath.WalkDir(filepath.Join(root, d), func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, m := range dynImport.FindAllStringSubmatch(string(b), -1) {
				if syms[m[2]] == nil {
					syms[m[2]] = map[string]bool{}
				}
				syms[m[2]]["_"+m[1]] = true
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	// Constants referenced as data rather than through cgo_import_dynamic.
	for lib, extra := range map[string][]string{
		"/System/Library/Frameworks/CoreFoundation.framework/Versions/A/CoreFoundation": {"_kCFAllocatorDefault", "_kCFTypeArrayCallBacks"},
		"/System/Library/Frameworks/Security.framework/Versions/A/Security":             {},
		"/usr/lib/libresolv.9.dylib": {},
	} {
		if syms[lib] == nil {
			syms[lib] = map[string]bool{}
		}
		for _, s := range extra {
			syms[lib][s] = true
		}
	}
	for lib, set := range syms {
		if strings.Contains(lib, "libSystem") {
			continue
		}
		var names []string
		for s := range set {
			names = append(names, s)
		}
		sort.Strings(names)
		base := filepath.Base(lib)
		file := filepath.Join(dir, strings.TrimSuffix(strings.TrimSuffix(base, ".dylib"), ".9")+".tbd")
		if strings.Contains(lib, ".framework/") {
			file = filepath.Join(dir, base+".framework", base+".tbd")
		}
		text := fmt.Sprintf("--- !tapi-tbd\ntbd-version: 4\ntargets: [ x86_64-macos, arm64-macos ]\ninstall-name: '%s'\n"+
			"exports:\n  - targets: [ x86_64-macos, arm64-macos ]\n    symbols: [ %s ]\n...\n", lib, strings.Join(names, ", "))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}
