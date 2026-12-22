package bind

import (
	"os"
	"path/filepath"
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
	dir := t.TempDir()
	for name, text := range map[string]string{"go.mod": "module example.com/x\n\ngo 1.21\n", "x.go": src} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	opts.Dir, opts.Env, opts.Patterns = dir, append(os.Environ(), "GOWORK=off"), []string{"."}
	m, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Generate(); err != nil {
		t.Fatal(err)
	}
	return m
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
