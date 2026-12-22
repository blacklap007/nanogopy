package bind

import (
	"fmt"
	"sort"
	"strings"
)

// Output is the result of Generate.
type Output struct {
	Go, C string
	Stubs map[string]string // module path ("" is the top level) -> .pyi text
}

func (m *Module) Generate() (*Output, error) {
	g := &goGen{m: m, imports: map[string]string{}, done: map[string]bool{}, cbIndex: map[string]int{}}
	src, fields, err := g.generate()
	if err != nil {
		return nil, err
	}
	return &Output{Go: src, C: g.generateC(fields), Stubs: m.stubs()}, nil
}

type stubGen struct {
	m        *Module
	pkg      *Pkg
	imports  map[string]bool
	siblings map[string]bool
	shadow   map[string]bool // builtins hidden by names in this module
}

func (s *stubGen) builtin(n string) string {
	if s.shadow[n] {
		s.imports["import builtins"] = true
		return "builtins." + n
	}
	return n
}
func (s *stubGen) from(mod, name string) string {
	s.imports["from "+mod+" import "+name+" as _"+name] = true
	return "_" + name
}
func (s *stubGen) ref(p *Pkg, name string) string {
	if p == s.pkg {
		return name
	}
	if p == s.m.Root { // a submodule cannot refer to its parent by name
		s.imports["from . import "+name+" as _root_"+name] = true
		return "_root_" + name
	}
	s.siblings[p.PyName] = true
	return p.PyName + "." + name
}

func (s *stubGen) typ(t *Type, d direction) string {
	switch t.Kind {
	case KBool:
		return s.builtin("bool")
	case KInt, KUint:
		return s.builtin("int")
	case KFloat:
		return s.builtin("float")
	case KComplex:
		return s.builtin("complex")
	case KStr:
		if isNamed(t.Go, pyPath, "Full") {
			return s.from("typing", "Literal") + `["` + strings.Join(fullValues, `", "`) + `"]`
		}
		return s.builtin("str")
	case KBytes:
		if d == decode {
			return s.from("collections.abc", "Buffer")
		}
		return s.builtin("bytes")
	case KBorrow, KInout:
		b := s.from("collections.abc", "Buffer")
		if t.Kind == KBorrow {
			b = s.from("collections.abc", "Sequence") + "[" + s.typ(t.Elem, d) + "] | " + b
		}
		return b
	case KMemview:
		return s.builtin("memoryview")
	case KSlice, KArray:
		if d == encode {
			return s.builtin("list") + "[" + s.typ(t.Elem, d) + "]"
		}
		r := s.from("collections.abc", "Sequence") + "[" + s.typ(t.Elem, d) + "]"
		if t.Elem.packed() {
			r += " | " + s.from("collections.abc", "Buffer")
		}
		return r
	case KMap:
		n := s.builtin("dict")
		if d == decode {
			n = s.from("collections.abc", "Mapping")
		}
		return n + "[" + s.typ(t.Key, d) + ", " + s.typ(t.Elem, d) + "]"
	case KClass:
		if t.Class == s.m.Sub {
			if s.pkg.Index > 0 {
				s.imports["from . import "+subName] = true
			}
			if d == encode {
				return subName // never None, unless there is also an error
			}
			return subName + " | None"
		}
		n := s.ref(t.Class.Pkg, t.Class.Name)
		if t.Nilable {
			n += " | None"
		}
		return n
	case KIface:
		return s.ref(t.Class.Pkg, t.Class.Name) + " | None"
	case KEnum:
		return s.ref(t.Enum.Pkg, t.Enum.Name)
	case KFunc:
		var ps []string
		for _, p := range t.Sig.Params {
			ps = append(ps, s.typ(p.Type, d.flip()))
		}
		args := "[" + strings.Join(ps, ", ") + "]"
		if t.Sig.Variadic {
			args = "..."
		}
		result := s.result(t.Sig, d)
		if d == decode { // Go accepts async callables too
			result += " | " + s.from("collections.abc", "Awaitable") + "[" + result + "]"
		}
		return s.from("collections.abc", "Callable") + "[" + args + ", " + result + "] | None"
	case KIter:
		return s.from("collections.abc", "Iterator") + "[" + s.typ(t.Elem, d) + "]"
	case KTuple:
		var is []string
		for _, i := range t.Items {
			is = append(is, s.typ(i, d))
		}
		return s.builtin("tuple") + "[" + strings.Join(is, ", ") + "]"
	case KTime:
		return s.from("datetime", "datetime")
	case KDuration:
		return s.from("datetime", "timedelta")
	case KOpt:
		return s.typ(t.Elem, d) + " | None"
	}
	return s.from("typing", "Any")
}

func (s *stubGen) result(sig *Sig, d direction) string {
	if t := s.m.result(sig); t != nil {
		return s.typ(t, d)
	}
	return "None"
}

func docstring(indent, doc string) string {
	if doc == "" {
		return ""
	}
	doc = strings.ReplaceAll(strings.ReplaceAll(doc, `\`, `\\`), `"""`, `\"\"\"`)
	if strings.HasSuffix(doc, `"`) {
		doc += " "
	}
	lines := strings.Split(doc, "\n")
	for i := 1; i < len(lines); i++ {
		if lines[i] != "" {
			lines[i] = indent + lines[i]
		}
	}
	if len(lines) > 1 {
		lines = append(lines, indent)
	}
	return indent + `"""` + strings.Join(lines, "\n") + "\"\"\"\n"
}

func (s *stubGen) fn(indent string, f *Func) string {
	var ps []string
	if f.Class != nil {
		ps = append(ps, "self")
	}
	if f.Kind == KindZero && len(f.Params) > 0 {
		ps = append(ps, "*")
	}
	for i, p := range f.Params {
		switch {
		case f.Kind == KindMethod && (f.Name == "__eq__" || f.Name == "__ne__"):
			ps = append(ps, p.Name+": "+s.builtin("object")+", /")
		case f.Variadic && i == len(f.Params)-1:
			ps = append(ps, "*"+p.Name+": "+s.typ(p.Type.Elem, decode))
		case f.Kind == KindZero:
			ps = append(ps, p.Name+": "+s.typ(p.Type, decode)+" = ...")
		case p.Default != "":
			ps = append(ps, p.Name+": "+s.typ(p.Type, decode)+" = "+p.Default)
		default:
			ps = append(ps, p.Name+": "+s.typ(p.Type, decode))
		}
	}
	def, result := "def", s.result(f.Sig, encode)
	if f.asyncIter() {
		result = s.from("collections.abc", "AsyncIterator") + "[" + s.typ(f.Results[0].Elem, encode) + "]"
	} else if f.Async {
		def = "async def"
	}
	head := fmt.Sprintf("%s%s %s(%s) -> %s:", indent, def, f.Name, strings.Join(ps, ", "), result)
	if doc := docstring(indent+"    ", f.Doc); doc != "" {
		return head + "\n" + doc
	}
	return head + " ...\n"
}

func (m *Module) stubs() map[string]string {
	out := map[string]string{}
	for _, p := range m.submodules() {
		out[p.PyName] = m.stub(p)
	}
	if m.Root != nil {
		out[""] = m.stub(m.Root)
		return out
	}
	var b strings.Builder
	b.WriteString("# Generated by nanogopy.\n")
	for _, p := range m.Pkgs {
		b.WriteString(importSub(p.PyName) + "\n")
	}
	b.WriteString(importCallable + "\n" + importMapping + "\n\n" + m.allStub(nil) + errorStubs)
	if m.Sub != nil {
		b.WriteString(subStub)
	}
	out[""] = b.String()
	return out
}

// importSub makes a submodule available in the stub of the top-level module.
func importSub(name string) string { return "from . import " + name + " as " + name }

const errorStubs = "class GoError(RuntimeError): ...\nclass GoPanic(GoError):\n    stack: str\n" +
	"def go_errors[**P, R](mapping: _Mapping[type[BaseException] | tuple[type[BaseException], ...], type[Exception]], /)" +
	" -> _Callable[[_Callable[P, R]], _Callable[P, R]]: ...\n"

var subStub = "class " + subName + ":\n" + docstring("    ", subDoc) + `    @property
    def dropped(self) -> int:
        """How many events were lost because the queue was full."""
    def check(self) -> None:
        """Raise the exception of the callback that ended the subscription, if any."""
    def close(self) -> None:
        """End the subscription, discard waiting events, and do the same as check().

        A callback that is running now is not interrupted.
        """
    def __enter__(self) -> GoSubscription: ...
    def __exit__(self, exc_type: object, exc: object, traceback: object) -> None: ...
`

const importCallable = "from collections.abc import Callable as _Callable"
const importMapping = "from collections.abc import Mapping as _Mapping"

func pyList(names []string) string {
	if len(names) == 0 {
		return "[]"
	}
	return `["` + strings.Join(names, `", "`) + `"]`
}

func (m *Module) allStub(p *Pkg) string {
	names := m.starNames(p)
	if names == nil {
		return ""
	}
	return "__all__ = " + pyList(names) + "\n\n"
}

func (m *Module) stub(p *Pkg) string {
	s := &stubGen{m: m, pkg: p, imports: map[string]bool{}, siblings: map[string]bool{}, shadow: map[string]bool{}}
	for n := range p.names {
		s.shadow[n] = true
	}
	for _, c := range m.Classes {
		if c.Pkg == p {
			for n := range c.names {
				s.shadow[n] = true
			}
		}
	}
	var b strings.Builder
	b.WriteString(m.allStub(p))
	if p == m.Root {
		for _, sub := range m.submodules() {
			s.imports[importSub(sub.PyName)] = true
		}
		s.imports[importCallable], s.imports[importMapping] = true, true
		b.WriteString(errorStubs)
		if m.Sub != nil {
			b.WriteString(subStub)
		}
	} else {
		s.imports["from . import GoError"] = true
	}
	for _, e := range m.Errors {
		if e.Pkg == p {
			fmt.Fprintf(&b, "class %s(GoError): ...\n", e.Name)
		}
	}
	for _, c := range m.Consts {
		if c.Pkg == p {
			fmt.Fprintf(&b, "%s: %s\n", c.Name, s.builtin(c.PyType))
		}
	}
	for _, e := range m.Enums {
		if e.Pkg != p {
			continue
		}
		base := "IntEnum"
		if e.Str {
			base = "StrEnum"
		}
		fmt.Fprintf(&b, "\nclass %s(%s):\n%s", e.Name, s.from("enum", base), docstring("    ", e.Doc))
		for _, x := range e.Members {
			fmt.Fprintf(&b, "    %s = %s\n", x.Name, x.Literal)
		}
	}
	for _, c := range m.Classes {
		if c.Pkg != p {
			continue
		}
		var bases []string
		for _, x := range c.Bases {
			bases = append(bases, s.ref(x.Pkg, x.Name))
		}
		head := "class " + c.Name
		if len(bases) > 0 {
			head += "(" + strings.Join(bases, ", ") + ")"
		}
		body := docstring("    ", c.Doc)
		for _, f := range c.Fields {
			get, set := s.typ(f.Type, encode), s.typ(f.Type, decode)
			if get == set {
				body += fmt.Sprintf("    %s: %s\n%s", f.Name, get, docstring("    ", f.Doc))
			} else {
				body += fmt.Sprintf("    @%s\n    def %s(self) -> %s: ...\n    @%s.setter\n    def %s(self, value: %s) -> None: ...\n",
					s.builtin("property"), f.Name, get, f.Name, f.Name, set)
			}
		}
		for _, f := range m.Funcs {
			if f.Class == c {
				body += s.fn("    ", f)
				if f.Name == "__eq__" && c.names["__hash__"] == "" {
					body += "    __hash__: " + s.from("typing", "ClassVar") + "[None]  # type: ignore[assignment]\n"
				}
			}
		}
		if body == "" {
			body = "    ...\n"
		}
		fmt.Fprintf(&b, "\n%s:\n%s", head, body)
	}
	b.WriteString("\n")
	for _, f := range m.Funcs {
		if f.Kind == KindFunc && f.Pkg == p {
			b.WriteString(s.fn("", f))
		}
	}
	if p != m.Root { // which has them already
		for n := range s.siblings {
			s.imports["from . import "+n] = true
		}
	}
	var imports []string
	for i := range s.imports {
		imports = append(imports, i)
	}
	sort.Strings(imports)
	head := "# Generated by nanogopy.\n" + docstring("", p.Doc)
	if len(imports) > 0 {
		head += strings.Join(imports, "\n") + "\n"
	}
	return head + "\n" + b.String()
}
