package bind

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSnake(t *testing.T) {
	for in, want := range map[string]string{
		"Add": "add", "ParseHTTPRequest": "parse_http_request", "HTTPServer": "http_server", "UserIDs": "user_ids",
		"URLs": "urls", "ID": "id", "X": "x", "Float64Value": "float64_value", "SHA256Sum": "sha256_sum",
		"already_snake": "already_snake", "GetX": "get_x", "XAxis": "x_axis", "IsOK": "is_ok", "Has": "has", "AsIs": "as_is",
	} {
		if got := snake(in); got != want {
			t.Errorf("snake(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplitTop(t *testing.T) {
	got := splitTop(`a=1, b="x,y", c=[1,2]`, ',')
	if len(got) != 3 || strings.TrimSpace(got[1]) != `b="x,y"` {
		t.Errorf("got %q", got)
	}
}

func load(t *testing.T, src string, opts Options) *Module {
	t.Helper()
	m, err := loadFiles(t, map[string]string{"x.go": src}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Generate(); err != nil {
		t.Fatal(err)
	}
	return m
}

func loadFiles(t *testing.T, files map[string]string, opts Options) (*Module, error) {
	t.Helper()
	dir := t.TempDir()
	put := func(name, text string) {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("go.mod", "module example.com/x\n\ngo 1.21\n")
	for name, text := range files {
		put(name, text)
	}
	opts.Dir, opts.Env = dir, append(os.Environ(), "GOWORK=off")
	if opts.Patterns == nil {
		opts.Patterns = []string{"."}
	}
	return Load(opts)
}

func TestStdlibNames(t *testing.T) {
	for name, clash := range map[string]bool{"json": true, "time": true, "cgi": true, "annotationlib": true, "test": true, "jsonx": false, "strings": false} {
		_, err := loadFiles(t, map[string]string{"x.go": "package " + name + "\n"}, Options{})
		if (err != nil) != clash || clash && !strings.Contains(err.Error(), "-name") {
			t.Errorf("package %s: %v", name, err)
		}
		if _, err := loadFiles(t, map[string]string{"x.go": "package " + name + "\n"}, Options{Name: "mine"}); err != nil {
			t.Errorf("package %s with another name: %v", name, err)
		}
		if _, err := loadFiles(t, map[string]string{"x.go": "package ok\n"}, Options{Name: name}); (err != nil) != clash {
			t.Errorf("-name %s: %v", name, err)
		}
	}
	// A submodule is only reachable through its parent, so it hides nothing.
	files := map[string]string{"json/x.go": "package json\n", "hash/x.go": "package hash\n"}
	m, err := loadFiles(t, files, Options{Name: "mine", Patterns: []string{"./json", "./hash"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.starNames(nil); !slices.Equal(got, []string{"GoError", "GoPanic", "go_errors", "json"}) {
		t.Errorf("names for *: %q", got)
	}
}

func TestStarNames(t *testing.T) {
	m := load(t, "package x\n\nfunc Open() {}\nfunc Max() {}\nfunc Good() {}\ntype TimeoutError struct{}\n", Options{})
	if got := m.starNames(m.Pkgs[0]); !slices.Equal(got, []string{"GoError", "GoPanic", "go_errors", "good"}) {
		t.Errorf("names for *: %q", got)
	}
	stub := m.stubs()[""]
	if !strings.Contains(stub, `__all__ = ["GoError", "GoPanic", "go_errors", "good"]`) || !strings.Contains(stub, "def open()") {
		t.Errorf("stub:\n%s", stub)
	}
	if m := load(t, "package x\n\nfunc Good() {}\n", Options{}); strings.Contains(m.stubs()[""], "__all__") {
		t.Error("__all__ although nothing is hidden")
	}
	m, err := loadFiles(t, map[string]string{"a/x.go": "package a\n\nfunc Map() {}\n", "b/x.go": "package b\n"},
		Options{Name: "top", Patterns: []string{"./a", "./b"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.starNames(m.Pkgs[0]); got == nil || len(got) != 0 {
		t.Errorf("only a builtin name: %#v", got)
	}
}

func TestRoot(t *testing.T) {
	const root, noRoot = "//py:root\n", "//py:no-root\n"
	for _, c := range []struct{ a, b, name, module, root, err string }{
		{"", "", "", "a", "a", ""}, // the first package gives the name
		{"", "", "b", "b", "b", ""},
		{"", "", "top", "top", "", ""},
		{noRoot, "", "", "a", "", ""},
		{"", root, "", "b", "b", ""},
		{"", root, "a", "a", "b", ""}, // the directive wins over the name
		{"// Package a does things.\n//\n" + root, "", "top", "top", "a", ""},
		{"//py:root\n\n// Package a has a separate directive.\n", "", "top", "top", "a", ""},
		{root, root, "", "", "", "both have //py:root"},
		{root + noRoot, "", "", "", "", "has both"},
		{"//py:root off\n", "", "", "", "", "takes no value"},
		{"//py:rooot\n", "", "", "", "", "//py:rooot cannot be used on a package"},
	} {
		m, err := loadFiles(t, map[string]string{"a/x.go": c.a + "package a\n", "b/x.go": c.b + "package b\n"},
			Options{Name: c.name, Patterns: []string{"./a", "./b"}})
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%+v: error %v", c, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%+v: %v", c, err)
			continue
		}
		got := ""
		if m.Root != nil {
			got = m.Root.PyName
		}
		if m.Name != c.module || got != c.root {
			t.Errorf("%+v: module %s, root %q", c, m.Name, got)
		}
	}
	// A single package is the module, whatever its name and directives.
	if m := load(t, noRoot+"package x\n", Options{Name: "top"}); m.Root == nil {
		t.Error("a single package became a submodule")
	}
}

func TestRootNames(t *testing.T) {
	files := map[string]string{
		"a/x.go":     "package a\n\nfunc B() {}\nfunc Good() {}\n",
		"b/x.go":     "package b\n",
		"sub/a/x.go": "package a\n",
	}
	m, err := loadFiles(t, files, Options{Patterns: []string{"./a", "./b"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(m.Skipped); got != `[{a.B Python name "b" is already used by the submodule b; rename the Go name with //py:name}]` {
		t.Errorf("skipped: %s", got)
	}
	// Two packages of the same name need a directive.
	if _, err := loadFiles(t, files, Options{Patterns: []string{"./a", "./sub/a"}}); err == nil || !strings.Contains(err.Error(), "two packages") {
		t.Errorf("error: %v", err)
	}
	files["a/x.go"] = "//py:root\n" + files["a/x.go"]
	if _, err := loadFiles(t, files, Options{Patterns: []string{"./a", "./sub/a"}}); err != nil {
		t.Error(err)
	}
}

// Files are parsed in parallel, which must not influence the result.
func TestStable(t *testing.T) {
	files := map[string]string{}
	for i := range 40 {
		// All files have a function called same in Python; the first one wins.
		pad := strings.Repeat("// padding\n", (i*7%5)*2000)
		files[fmt.Sprintf("f%02d.go", i)] = fmt.Sprintf("package x\n\n%s\nfunc F%d() {}\n\n//py:name same\nfunc G%d() {}\n\ntype T%d struct{}\n", pad, i, i, i)
	}
	var first string
	for i := range 8 {
		m, err := loadFiles(t, files, Options{})
		if err != nil {
			t.Fatal(err)
		}
		g, err := m.Generate()
		if err != nil {
			t.Fatal(err)
		}
		all := g.Go + g.C + fmt.Sprint(g.Stubs, m.Skipped)
		if i == 0 {
			first = all
			if !strings.Contains(fmt.Sprint(m.Skipped), "already used by G0") {
				t.Errorf("the first file does not win: %v", m.Skipped[0])
			}
		} else if all != first {
			t.Fatal("two runs gave different results")
		}
	}
}

// Everything that cannot be bound is reported, never silently dropped.
func TestSkipped(t *testing.T) {
	m := load(t, `package x

import ("io"; "net/http")

type Rec []Rec
type Celsius float64
func (Celsius) F() float64 { return 0 }
type Con interface{ ~int | ~string }

func A(io.Reader)              {}
func B(*http.Request)          {}
func C(struct{ X int })        {}
func D(Rec)                    {}
func E(error)                  {}
func F() (error, int)          { return nil, 0 }
func G(**int)                  {}
func H(map[*int]string)        {}
func GetURL()                  {}
func GetUrl()                  {}
//py:borrow s
func I(s []string)             {}
//py:nonsense
func J()                       {}
//py:default a=1
func K(a, b int)               {}
//py:hold-gil
func L(f func())               {}
//py:name not-valid
func M()                       {}
func Ok(a Celsius) Celsius     { return a }
`, Options{})
	got := map[string]string{}
	for _, s := range m.Skipped {
		got[strings.TrimPrefix(s.Name, "x.")] = s.Reason
	}
	for _, n := range []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K", "L", "M", "GetUrl", "Celsius.F", "Con"} {
		if got[n] == "" {
			t.Errorf("%s was not reported", n)
		}
	}
	if len(m.Funcs) != 2 {
		t.Errorf("bound %d functions, want GetURL and Ok", len(m.Funcs))
	}
}

func TestCallbackWarning(t *testing.T) {
	m := load(t, `package x

type T struct {
	Bad  func(int)
	Good func(int) error
}
func F(cb func())                 {}
func G(cb func(string) error)     {}
func H() func()                   { return nil }
func (*T) M(n int, f func() bool) {}
`, Options{})
	got := strings.Join(m.Warnings, "\n")
	for _, n := range []string{"x.F: callback cb", "x.T.M: callback f", "x.T.Bad: callback field"} {
		if !strings.Contains(got, n) {
			t.Errorf("no warning for %s", n)
		}
	}
	if len(m.Warnings) != 3 {
		t.Errorf("want 3 warnings, got:\n%s", got)
	}
}

func TestAsync(t *testing.T) {
	m := load(t, `package x

import ("context"; "iter")

type T struct{}
//py:async
func NewT() *T { return nil }
//py:async
func (*T) String() string { return "" }
//py:async
//py:hold-gil
func Hold() {}
//py:async
func NoCtx() {}
//py:async
func Good(ctx context.Context) error { return nil }
//py:async
func Items() (iter.Seq[int], error) { return nil, nil }
`, Options{})
	skipped := map[string]bool{}
	for _, s := range m.Skipped {
		skipped[s.Name] = strings.Contains(s.Reason, "//py:async cannot")
	}
	for _, n := range []string{"x.NewT", "x.T.String", "x.Hold"} {
		if !skipped[n] {
			t.Errorf("%s was not refused: %v", n, m.Skipped)
		}
	}
	if len(m.Warnings) != 1 || !strings.Contains(m.Warnings[0], "x.NoCtx") {
		t.Errorf("want one warning, for NoCtx: %q", m.Warnings)
	}
	stub := m.stubs()[""]
	for _, s := range []string{"async def good() -> None", "\ndef items() -> _AsyncIterator[int]"} {
		if !strings.Contains(stub, s) {
			t.Errorf("no %q in\n%s", s, stub)
		}
	}
}

func TestGoNames(t *testing.T) {
	m := load(t, "package x\n\ntype Mode int\nconst ModeFast Mode = 1\nconst MaxSize = 3\nfunc DoIt(fooBar int) {}\n", Options{GoNames: true})
	if m.Funcs[0].Name != "DoIt" || m.Funcs[0].Params[0].Name != "fooBar" || m.Enums[0].Members[0].Name != "ModeFast" || m.Consts[0].Name != "MaxSize" {
		t.Errorf("names were changed: %+v %+v %+v", m.Funcs[0], m.Enums[0], m.Consts[0])
	}
}

func TestCString(t *testing.T) {
	if got := cstr("a\"\\\n?é1"); got != `"a\"\\\n\077\303\2511"` {
		t.Error(got)
	}
}

func TestSubscription(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	mod := "module example.com/x\n\ngo 1.26.0\n\nrequire github.com/blacklap007/nanogopy v0.0.0\n\nreplace github.com/blacklap007/nanogopy => " + root + "\n"
	src := `package a

import "github.com/blacklap007/nanogopy/py"

type T struct{}
type GoSubscription struct{}

//py:default full="block"
func (T) Watch(f func(int) error, full py.Full) *py.Subscription { return nil }
func Stop(s *py.Subscription)                                     {}
func Value(s py.Subscription)                                     {}
func Queue() *py.Queue[int]                                       { return nil }

//py:default full="blok"
func Typo(full py.Full) {}
`
	files := map[string]string{"go.mod": mod, "a/x.go": src, "b/x.go": "package b\n\nfunc F() {}\n"}
	for _, patterns := range [][]string{{"./a"}, {"./a", "./b"}} {
		m, err := loadFiles(t, files, Options{Name: "mine", Patterns: patterns})
		if err != nil {
			t.Fatal(err)
		}
		g, err := m.Generate()
		if err != nil {
			t.Fatal(err)
		}
		skipped := fmt.Sprint(m.Skipped)
		for _, s := range []string{"use *py.Subscription", "that its method Subscription returns", "must be one of", "reserved by nanogopy"} {
			if !strings.Contains(skipped, s) {
				t.Errorf("not reported: %s\n%s", s, skipped)
			}
		}
		top, a := g.Stubs[""], g.Stubs[""]
		if len(patterns) > 1 {
			a = g.Stubs["a"]
			if !strings.Contains(a, "from . import GoSubscription") || strings.Contains(g.Stubs["b"], "GoSubscription") {
				t.Errorf("imports in stubs:\n%s\n%s", a, g.Stubs["b"])
			}
		}
		if strings.Count(top, "class GoSubscription:") != 1 ||
			!strings.Contains(a, `def watch(self, f: _Callable[[int], None | _Awaitable[None]] | None, full: _Literal["block", "drop_oldest", "drop_newest"] = "block") -> GoSubscription: ...`) ||
			!strings.Contains(a, "def stop(s: GoSubscription | None) -> None: ...") {
			t.Errorf("stubs:\n%s\n%s", top, a)
		}
	}
	if m := load(t, "package x\n\nfunc Open() {}\n", Options{}); m.Sub != nil || strings.Contains(fmt.Sprint(m.stubs()), "GoSubscription") {
		t.Error("GoSubscription although it is not used")
	}
}
