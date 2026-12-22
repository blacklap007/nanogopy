package rt

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every CPython symbol the runtime looks up must be in the stable ABI, with
// the version recorded in the table; anything after 3.12 must be optional.
func TestStableABI(t *testing.T) {
	b, err := os.ReadFile("testdata/stable_abi.txt")
	if err != nil {
		t.Fatal(err)
	}
	added := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] != "#" {
			added[f[0]] = f[1]
		}
	}
	n := 0
	for _, m := range regexp.MustCompile(`X\([^,()]+, (\w+), \(.*\), (\d+)\)`).FindAllStringSubmatch(api, -1) {
		n++
		if got := added[m[1]]; got != "3."+m[2] {
			t.Errorf("%s: table says 3.%s, CPython says %q", m[1], m[2], got)
		}
		if len(m[2]) == 2 && m[2] > "12" && !regexp.MustCompile(`if \(py\.`+m[1]+`\)`).MatchString(csrc) {
			t.Errorf("%s was added in 3.%s but is used without a check", m[1], m[2])
		}
	}
	if want := strings.Count(api, "\n  X("); n < 60 || n > want {
		t.Errorf("parsed %d functions", n)
	}
	for _, m := range regexp.MustCompile(`X\((PyExc_\w+)\)`).FindAllStringSubmatch(api, -1) {
		if added[m[1]] == "" {
			t.Errorf("%s is not in the stable ABI", m[1])
		}
	}
	for _, m := range regexp.MustCompile(`lookup\("(\w+)"\)`).FindAllStringSubmatch(csrc, -1) {
		if added[m[1]] == "" {
			t.Errorf("%s is not in the stable ABI", m[1])
		}
	}
	// The runtime must not reach Python any other way.
	if strings.Contains(csrc+types+api, "Python.h") {
		t.Error("the runtime must not include Python.h")
	}
}
