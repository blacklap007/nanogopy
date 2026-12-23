package e2e

import (
	"archive/zip"
	"bytes"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"fmt"
	"io"
	"strings"
	"testing"
)

// wheelDiff says where two wheels differ, for the log of a failed test on a
// computer that nobody can look at.
func wheelDiff(a, b []byte) string {
	x, errX := zip.NewReader(bytes.NewReader(a), int64(len(a)))
	y, errY := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if errX != nil || errY != nil {
		return fmt.Sprint("not a wheel: ", errX, errY)
	}
	if len(x.File) != len(y.File) {
		return fmt.Sprintf("%d and %d files", len(x.File), len(y.File))
	}
	var out strings.Builder
	for i := range x.File {
		p, q := contents(x.File[i]), contents(y.File[i])
		if x.File[i].Name != y.File[i].Name {
			fmt.Fprintf(&out, "file %d is %s or %s\n", i, x.File[i].Name, y.File[i].Name)
		} else if !bytes.Equal(p, q) && !strings.HasSuffix(x.File[i].Name, "/RECORD") { // which has the hashes
			fmt.Fprintf(&out, "%s:\n%s", x.File[i].Name, bytesDiff(p, q))
		}
	}
	return out.String()
}

func contents(f *zip.File) []byte {
	r, err := f.Open()
	if err != nil {
		return []byte(err.Error())
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		return []byte(err.Error())
	}
	return b
}

// bytesDiff lists the first ranges that differ, with their surroundings.
func bytesDiff(p, q []byte) string {
	var out strings.Builder
	if len(p) != len(q) {
		fmt.Fprintf(&out, "  %d and %d bytes\n", len(p), len(q))
	}
	const near, most = 16, 12 // differences closer than near are shown as one
	n, ranges, total := min(len(p), len(q)), 0, 0
	for i := 0; i < n; i++ {
		if p[i] == q[i] {
			continue
		}
		end := i + 1
		for j := i; j < min(n, end+near); j++ {
			if p[j] != q[j] {
				end = j + 1
				total++
			}
		}
		if ranges++; ranges <= most {
			from, to := max(0, i-16), min(n, min(end, i+48)+16)
			fmt.Fprintf(&out, "  %#x-%#x in %s\n    %q\n    %q\n", i, end, section(p, uint64(i)), p[from:to], q[from:to])
		}
		i = end - 1
	}
	fmt.Fprintf(&out, "  %d bytes differ, in %d places\n", total, ranges)
	return out.String()
}

// section names the part of a binary at a file offset.
func section(b []byte, off uint64) string {
	r := bytes.NewReader(b)
	if f, err := pe.NewFile(r); err == nil {
		for _, s := range f.Sections {
			if off >= uint64(s.Offset) && off < uint64(s.Offset)+uint64(s.Size) {
				return fmt.Sprintf("%s+%#x", s.Name, off-uint64(s.Offset))
			}
		}
	} else if f, err := macho.NewFile(r); err == nil {
		for _, l := range f.Loads {
			if s, ok := l.(*macho.Segment); ok && off >= s.Offset && off < s.Offset+s.Filesz {
				return fmt.Sprintf("%s+%#x", s.Name, off-s.Offset)
			}
		}
	} else if f, err := elf.NewFile(r); err == nil {
		for _, s := range f.Sections {
			if s.Type != elf.SHT_NOBITS && off >= s.Offset && off < s.Offset+s.FileSize {
				return fmt.Sprintf("%s+%#x", s.Name, off-s.Offset)
			}
		}
	}
	return "no section"
}

func TestWheelDiff(t *testing.T) {
	wheel := func(text string) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for _, name := range []string{"x/same", "x/lib", "x/RECORD"} {
			w, err := z.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if name == "x/same" {
				io.WriteString(w, "same")
			} else {
				io.WriteString(w, text)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	pad := strings.Repeat("-", 100)
	a := wheel(pad + "/tmp/one/" + pad + "A")
	if d := wheelDiff(a, a); d != "" {
		t.Errorf("no difference: %s", d)
	}
	d := wheelDiff(a, wheel(pad+"/tmp/two/"+pad+"B"))
	for _, want := range []string{"x/lib:", "0x69-0x6c in no section", `/tmp/one/---`, `/tmp/two/---`, "in 2 places"} {
		if !strings.Contains(d, want) {
			t.Errorf("%q is not in:\n%s", want, d)
		}
	}
	if strings.Contains(d, "same") || strings.Contains(d, "RECORD") {
		t.Errorf("too much:\n%s", d)
	}
}
