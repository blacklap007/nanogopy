package build

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Meta is the distribution metadata written to a wheel.
type Meta struct {
	Name, Version, Summary string
}

// A practical subset of PEP 440, in normalized spelling.
var versionRE = regexp.MustCompile(`^(\d+!)?\d+(\.\d+)*((a|b|rc)\d+)?(\.post\d+)?(\.dev\d+)?(\+[a-z0-9]+(\.[a-z0-9]+)*)?$`)
var nameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)

func (m Meta) Check() error {
	if !versionRE.MatchString(m.Version) {
		return fmt.Errorf("%q is not a valid Python version; use a form like 1.2.3 or 1.2.3rc1", m.Version)
	}
	if !nameRE.MatchString(m.Name) {
		return fmt.Errorf("%q is not a valid distribution name", m.Name)
	}
	if strings.ContainsAny(m.Summary, "\r\n") {
		return errors.New("the summary must be a single line")
	}
	return nil
}

// WriteWheel packs the module. A free-threaded wheel holds the same binary
// under the file name and tags that Python 3.15+ expects.
func (a *Artifact) WriteWheel(dir string, meta Meta, freethreaded bool) (string, error) {
	if err := meta.Check(); err != nil {
		return "", err
	}
	py, abis := "cp312", []string{"abi3"}
	requires := ">=3.12"
	if freethreaded {
		py, abis, requires = "cp315", []string{"abi3", "abi3t"}, ">=3.15"
	}
	dist := strings.ToLower(regexp.MustCompile(`[-_.]+`).ReplaceAllString(meta.Name, "_"))
	info := dist + "-" + meta.Version + ".dist-info/"
	pkg := a.Module.Name + "/"

	type entry struct {
		name string
		data []byte
		mode os.FileMode
	}
	entries := []entry{
		{pkg + "__init__" + a.Target.Suffix(freethreaded), a.Binary, 0o755},
		{pkg + "py.typed", nil, 0o644},
	}
	for _, sub := range slices.Sorted(maps.Keys(a.Stubs)) { // the same input gives the same wheel
		text := a.Stubs[sub]
		if sub == "" {
			sub = "__init__"
		}
		entries = append(entries, entry{pkg + sub + ".pyi", []byte(text), 0o644})
	}
	metadata := fmt.Sprintf("Metadata-Version: 2.1\nName: %s\nVersion: %s\n", meta.Name, meta.Version)
	if meta.Summary != "" {
		metadata += "Summary: " + meta.Summary + "\n"
	}
	metadata += "Requires-Python: " + requires + "\n"
	wheel := "Wheel-Version: 1.0\nGenerator: nanogopy\nRoot-Is-Purelib: false\n"
	for _, abi := range abis {
		wheel += fmt.Sprintf("Tag: %s-%s-%s\n", py, abi, a.Target.Wheel)
	}
	entries = append(entries, entry{info + "METADATA", []byte(metadata), 0o644}, entry{info + "WHEEL", []byte(wheel), 0o644})

	record := ""
	for _, e := range entries {
		sum := sha256.Sum256(e.data)
		record += fmt.Sprintf("%s,sha256=%s,%d\n", e.name, base64.RawURLEncoding.EncodeToString(sum[:]), len(e.data))
	}
	entries = append(entries, entry{info + "RECORD", []byte(record + info + "RECORD,,\n"), 0o644})

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%s-%s-%s-%s.whl", dist, meta.Version, py, strings.Join(abis, "."), a.Target.Wheel))
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	z := zip.NewWriter(f)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate, Modified: time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)}
		h.SetMode(e.mode)
		w, err := z.CreateHeader(h)
		if err != nil {
			return "", err
		}
		if _, err := w.Write(e.data); err != nil {
			return "", err
		}
	}
	if err := z.Close(); err != nil {
		return "", err
	}
	return path, f.Close()
}
