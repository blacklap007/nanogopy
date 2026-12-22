// Package bind inspects Go packages and generates the glue that exposes them
// to Python: Go thunks, C descriptor tables and type stubs.
package bind

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

type Options struct {
	Name     string // Python module name; default: name of the //py:root package or the first one
	GoNames  bool   // keep Go spelling instead of snake_case
	Dir      string
	Env      []string
	Tags     string
	Patterns []string
}

// Skip records an exported identifier that was not bound, and why.
type Skip struct{ Name, Reason string }

// Module is everything the generators need to know.
type Module struct {
	Name     string
	RootDir  string // directory of the main Go module
	Pkgs     []*Pkg
	Root     *Pkg // its names are in the top-level module; nil if all packages are submodules
	Classes  []*Class
	Enums    []*Enum
	Errors   []*ErrVar
	Consts   []*Const
	Funcs    []*Func
	Skipped  []Skip
	Warnings []string
	UsesPy   bool   // some package imports package py
	Sub      *Class // for *py.Subscription; nil if not used
	opts     Options
	mainPath string
	classOf  map[*types.TypeName]*Class
	enumOf   map[*types.TypeName]*Enum
	bound    map[*types.Package]*Pkg
	types    map[string]*Type
	order    []*Type
	docs     map[token.Pos]docInfo
	fset     *token.FileSet
}

type docInfo struct {
	text string
	dir  map[string]string
}

type Pkg struct {
	Types  *types.Package
	PyName string
	Doc    string
	Index  int               // of the Python module; 0 is the top level
	dir    map[string]string // directives above the package clause
	names  map[string]string // Python name -> Go name, to detect clashes
}

type Class struct {
	Obj     *types.TypeName
	Name    string
	Doc     string
	Pkg     *Pkg
	Index   int
	Iface   *types.Interface // nil for structs
	Adapter []*Method        // interface methods callable on Python objects; nil if not possible
	Fields  []*Field
	Bases   []*Class
	names   map[string]string
	hasCtor bool
}

type Field struct {
	Name, Doc, GoName string
	Type              *Type
	ReadOnly          bool // GoName is a method
}

type Method struct {
	Go, Py string
	Sig    *Sig
}

type Enum struct {
	Obj     *types.TypeName
	Name    string
	Doc     string
	Pkg     *Pkg
	Index   int
	Str     bool
	Members []Member
}
type Member struct{ Name, Literal string }
type ErrVar struct {
	Name, Doc string
	Pkg       *Pkg
	Obj       types.Object
}
type Const struct {
	Name, Literal, PyType string
	Pkg                   *Pkg
}

type Param struct {
	Name    string
	Type    *Type
	Default string
}

type Sig struct {
	Params   []Param
	Results  []*Type
	Ctx, Err bool
	Variadic bool
}

type FuncKind int

const (
	KindFunc FuncKind = iota
	KindMethod
	KindCtor    // calls a NewT function
	KindZero    // T(field=value)
	KindClosure // a func value returned by Go
)

type Func struct {
	*Sig
	Name, Doc string
	Go        string // Go identifier
	Kind      FuncKind
	Pkg       *Pkg
	Class     *Class
	HoldGIL   bool
	NoPin     bool
	Helper    bool // Go is a function of package py that takes the receiver
	Async     bool // Python awaits it, or iterates over it with async for
	Closure   *Type
	Thunk     int
}

// asyncIter reports whether the result is for "async for" instead of "await".
func (f *Func) asyncIter() bool {
	return f.Async && len(f.Results) == 1 && f.Results[0].Kind == KIter
}

func (m *Module) skip(name, format string, args ...any) {
	m.Skipped = append(m.Skipped, Skip{name, fmt.Sprintf(format, args...)})
}

// Load type-checks the packages for the target platform and builds the model.
func Load(opts Options) (*Module, error) {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo |
			packages.NeedImports | packages.NeedModule | packages.NeedFiles | packages.NeedExportFile,
		Dir: opts.Dir, Env: opts.Env, Fset: token.NewFileSet(),
	}
	if opts.Tags != "" {
		cfg.BuildFlags = []string{"-tags=" + opts.Tags}
	}
	pkgs, err := packages.Load(cfg, opts.Patterns...)
	if err != nil {
		return nil, err
	}
	if len(pkgs) == 0 {
		return nil, noPackages(opts)
	}
	m := &Module{
		opts: opts, Name: opts.Name,
		classOf: map[*types.TypeName]*Class{}, enumOf: map[*types.TypeName]*Enum{},
		bound: map[*types.Package]*Pkg{}, types: map[string]*Type{}, docs: map[token.Pos]docInfo{}, fset: cfg.Fset,
	}
	for _, p := range pkgs {
		if len(p.Errors) > 0 {
			var b strings.Builder
			for _, e := range p.Errors {
				fmt.Fprintf(&b, "\n  %s", e)
			}
			return nil, fmt.Errorf("package %s does not build:%s", p.PkgPath, b.String())
		}
		if p.Name == "main" {
			return nil, fmt.Errorf("%s is a main package; Go does not allow importing it", p.PkgPath)
		}
		if p.Module != nil && p.Module.Main {
			m.RootDir, m.mainPath = p.Module.Dir, p.Module.Path
		}
		m.UsesPy = m.UsesPy || p.Imports[pyPath] != nil || importsPy(p.Types, map[*types.Package]bool{})
		pk := &Pkg{Types: p.Types, PyName: safe(p.Name), dir: map[string]string{}, names: reservedNames()}
		m.bound[p.Types] = pk
		m.Pkgs = append(m.Pkgs, pk)
		for _, f := range p.Syntax {
			if f.Doc != nil && pk.Doc == "" {
				pk.Doc = strings.TrimSpace(f.Doc.Text())
			}
			for _, g := range f.Comments {
				if g.Pos() < f.Package {
					maps.Copy(pk.dir, directives(g))
				}
			}
			m.collectDocs(f)
		}
	}
	if m.Name == "" {
		m.Name = m.Pkgs[0].PyName
		for _, p := range m.Pkgs {
			if _, ok := p.dir["root"]; ok {
				m.Name = p.PyName
				break
			}
		}
	}
	if !isPyIdent(m.Name) || !isASCII(m.Name) {
		return nil, fmt.Errorf("%q is not a usable module name", m.Name)
	}
	if stdlibModules[m.Name] {
		return nil, fmt.Errorf("the module cannot be named %s, because Python's standard library has a module of that name; "+
			"choose another name with -name", m.Name)
	}
	if err := m.placePackages(); err != nil {
		return nil, err
	}
	m.collectTypes()
	m.collectMembers()
	return m, nil
}

// placePackages decides which package, if any, is the top-level module, and
// makes the others submodules.
func (m *Module) placePackages() error {
	var named []*Pkg // candidates because of their name
	for _, p := range m.Pkgs {
		for _, key := range slices.Sorted(maps.Keys(p.dir)) {
			if key != "root" && key != "no-root" {
				return fmt.Errorf("package %s: //py:%s cannot be used on a package", p.Types.Path(), key)
			}
			if p.dir[key] != "" {
				return fmt.Errorf("package %s: //py:%s takes no value", p.Types.Path(), key)
			}
		}
		_, root := p.dir["root"]
		_, noRoot := p.dir["no-root"]
		switch {
		case root && noRoot:
			return fmt.Errorf("package %s has both //py:root and //py:no-root", p.Types.Path())
		case root && m.Root != nil:
			return fmt.Errorf("packages %s and %s both have //py:root", m.Root.Types.Path(), p.Types.Path())
		case root:
			m.Root = p
		case !noRoot && p.PyName == m.Name:
			named = append(named, p)
		}
	}
	if len(m.Pkgs) == 1 {
		m.Root = m.Pkgs[0] // there is nothing to separate it from
	} else if m.Root == nil && len(named) == 1 {
		m.Root = named[0]
	}
	seen := map[string]bool{}
	for _, p := range m.submodules() {
		if seen[p.PyName] {
			return fmt.Errorf("two packages are named %s; //py:root can put one of them in the top-level module", p.PyName)
		}
		if _, ok := reservedNames()[p.PyName]; ok {
			return fmt.Errorf("a package cannot be named %s; nanogopy uses this name", p.PyName)
		}
		seen[p.PyName] = true
		p.Index = len(seen)
		if m.Root != nil {
			m.Root.names[p.PyName] = subPrefix + p.PyName
		}
	}
	return nil
}

// subPrefix marks names in Pkg.names that belong to a submodule.
const subPrefix = "the submodule "

// submodules returns the packages that are not the top-level module.
func (m *Module) submodules() []*Pkg {
	return slices.DeleteFunc(slices.Clone(m.Pkgs), func(p *Pkg) bool { return p == m.Root })
}

// noPackages asks the go command why nothing was loaded; package packages
// hides, for example, that go.mod is incomplete.
func noPackages(opts Options) error {
	cmd := exec.Command("go", append([]string{"list", "--"}, opts.Patterns...)...)
	cmd.Dir, cmd.Env = opts.Dir, opts.Env
	out, err := cmd.CombinedOutput()
	if err == nil {
		return errors.New("no packages match")
	}
	return fmt.Errorf("no packages could be loaded:\n%s", strings.TrimSpace(string(out)))
}

// importsPy looks for package py among the known dependencies of p.
func importsPy(p *types.Package, seen map[*types.Package]bool) bool {
	if seen[p] {
		return false
	}
	seen[p] = true
	for _, i := range p.Imports() {
		if i.Path() == pyPath || importsPy(i, seen) {
			return true
		}
	}
	return false
}

// warnCallback reports a callback type that cannot return a Python exception.
func (m *Module) warnCallback(label, what string, t *Type) {
	if t.Kind == KFunc && !t.Sig.Err {
		m.Warnings = append(m.Warnings, fmt.Sprintf("%s: %s has no error result; "+
			"if a goroutine calls it, a Python exception ends the process", label, what))
	}
}

func isASCII(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r > 127 }) < 0
}

func (m *Module) collectDocs(f *ast.File) {
	put := func(pos token.Pos, groups ...*ast.CommentGroup) {
		d := docInfo{dir: directives(groups...)}
		for _, g := range groups {
			if t := strings.TrimSpace(g.Text()); t != "" {
				d.text = t
				break
			}
		}
		m.docs[pos] = d
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			put(n.Name.Pos(), n.Doc)
			return false
		case *ast.GenDecl:
			for _, s := range n.Specs {
				var outer *ast.CommentGroup
				if !n.Lparen.IsValid() {
					outer = n.Doc
				}
				switch s := s.(type) {
				case *ast.TypeSpec:
					put(s.Name.Pos(), s.Doc, outer)
				case *ast.ValueSpec:
					for _, id := range s.Names {
						put(id.Pos(), s.Doc, outer, s.Comment)
					}
				}
			}
		case *ast.Field:
			for _, id := range n.Names {
				put(id.Pos(), n.Doc, n.Comment)
			}
		}
		return true
	})
}

func (m *Module) pyName(o types.Object) string {
	if n := m.docs[o.Pos()].dir["name"]; n != "" {
		return n
	}
	if m.opts.GoNames {
		return safe(o.Name())
	}
	return safe(snake(o.Name()))
}

func (m *Module) skipped(o types.Object) bool {
	_, ok := m.docs[o.Pos()].dir["skip"]
	return ok
}

// claim reserves a Python name; on a clash the later Go name is reported.
func (m *Module) claim(names map[string]string, py, goName string) bool {
	if !isPyIdent(py) {
		m.skip(goName, "%q is not a valid Python name", py)
		return false
	}
	if old, ok := names[py]; ok {
		if old == "" {
			old = "a name reserved by nanogopy"
		}
		if strings.HasPrefix(old, subPrefix) {
			m.skip(m.Root.Types.Name()+"."+goName, "Python name %q is already used by %s; rename the Go name with //py:name", py, old)
			return false
		}
		m.skip(goName, "Python name %q is already used by %s", py, old)
		return false
	}
	names[py] = goName
	return true
}

// exported returns the exported objects of p in source order.
func (m *Module) exported(p *Pkg) []types.Object {
	s := p.Types.Scope()
	var out []types.Object
	for _, n := range s.Names() {
		if o := s.Lookup(n); o.Exported() {
			out = append(out, o)
		}
	}
	// Not by Pos: files are parsed in parallel, so its order across files varies.
	slices.SortFunc(out, func(a, b types.Object) int {
		x, y := m.fset.Position(a.Pos()), m.fset.Position(b.Pos())
		return cmp.Or(strings.Compare(x.Filename, y.Filename), cmp.Compare(x.Offset, y.Offset))
	})
	return out
}

// starNames returns the names that "from module import *" should give, for
// package p or, with nil, for a top-level module that is not a package. It leaves out
// names that would hide a Python builtin. If there are none, it returns nil,
// since Python's default is right then.
func (m *Module) starNames(p *Pkg) []string {
	names, hides := map[string]bool{}, false
	add := func(n string) {
		if builtinNames[n] {
			hides = true
		} else if !strings.HasPrefix(n, "_") {
			names[n] = true
		}
	}
	if p == nil {
		for _, sub := range m.Pkgs {
			add(sub.PyName)
		}
		p = &Pkg{names: reservedNames()}
	}
	for n, goName := range p.names {
		if n == subName && goName == "" && m.Sub == nil {
			continue
		}
		if goName != "" || p.Index == 0 { // submodules do not have nanogopy's own names
			add(n)
		}
	}
	if !hides {
		return nil
	}
	return slices.AppendSeq([]string{}, slices.Values(slices.Sorted(maps.Keys(names))))
}

// subName is the Python class for *py.Subscription.
const subName = "GoSubscription"

// reservedNames are those that nanogopy itself puts in the top-level module.
func reservedNames() map[string]string {
	return map[string]string{"GoError": "", "GoPanic": "", "go_errors": "", subName: ""}
}

// subscription returns the type for *py.Subscription.
func (m *Module) subscription(t *types.Pointer) *Type {
	if m.Sub == nil {
		obj := types.Unalias(t.Elem()).(*types.Named).Obj()
		m.UsesPy = true
		m.Sub = &Class{Obj: obj, Name: subName, Doc: subDoc, Pkg: &Pkg{Types: obj.Pkg()}, Index: len(m.Classes)}
		m.Classes = append(m.Classes, m.Sub)
	}
	return &Type{Kind: KClass, Go: t, Class: m.Sub, Nilable: true}
}

const subDoc = "The connection between a callback and a Go source of events.\n\nLeaving a with block closes it."

// addSubMembers gives GoSubscription its attributes. Keep in sync with subStub.
func (m *Module) addSubMembers() {
	c := m.Sub
	self, err := m.classify(types.NewPointer(c.Obj.Type()))
	if err != nil {
		panic(err)
	}
	c.Fields = []*Field{{Name: "dropped", GoName: "Dropped", Type: m.mustBasic(types.Typ[types.Int]), ReadOnly: true,
		Doc: "How many events were lost because the queue was full."}}
	var exc []Param
	for _, n := range []string{"exc_type", "exc", "traceback"} {
		obj := types.NewPointer(c.Pkg.Types.Scope().Lookup("Object").Type())
		exc = append(exc, Param{Name: n, Type: m.mustBasic(obj)})
	}
	for _, f := range []*Func{
		{Name: "check", Go: "Err", Sig: &Sig{Err: true}, Doc: "Raise the exception of the callback that ended the subscription, if any."},
		{Name: "close", Go: "Close", Sig: &Sig{Err: true}, Doc: "End the subscription, discard waiting events, and do the same as check().\n\n" +
			"A callback that is running now is not interrupted."},
		{Name: "__enter__", Go: "Enter", Helper: true, Sig: &Sig{Results: []*Type{self}}},
		{Name: "__exit__", Go: "Exit", Helper: true, Sig: &Sig{Params: exc, Err: true}},
	} {
		f.Kind, f.Class, f.Pkg = KindMethod, c, c.Pkg
		m.Funcs = append(m.Funcs, f)
	}
}

func qual(p *Pkg, o types.Object) string { return p.Types.Name() + "." + o.Name() }

// collectTypes registers classes and enums, so that signatures can refer to them.
func (m *Module) collectTypes() {
	for _, p := range m.Pkgs {
		objs := m.exported(p)
		consts := map[*types.TypeName][]*types.Const{}
		for _, o := range objs {
			if c, ok := o.(*types.Const); ok && !m.skipped(c) {
				if n, ok := types.Unalias(c.Type()).(*types.Named); ok {
					consts[n.Obj()] = append(consts[n.Obj()], c)
				}
			}
		}
		for _, o := range objs {
			tn, ok := o.(*types.TypeName)
			if !ok || m.skipped(o) || tn.IsAlias() {
				continue
			}
			named := tn.Type().(*types.Named)
			if named.TypeParams().Len() > 0 {
				m.skip(qual(p, o), "generic types are not supported")
				continue
			}
			name := m.docs[o.Pos()].dir["name"]
			if name == "" {
				name = o.Name()
			}
			doc := m.docs[o.Pos()].text
			switch u := named.Underlying().(type) {
			case *types.Interface:
				if !u.IsMethodSet() {
					m.skip(qual(p, o), "type constraints are not supported")
					continue
				}
				if u.NumMethods() == 0 {
					continue // treated as any
				}
				if m.claim(p.names, name, o.Name()) {
					m.addClass(&Class{Obj: tn, Name: name, Doc: doc, Pkg: p, Iface: u})
				}
			case *types.Struct:
				if m.claim(p.names, name, o.Name()) {
					m.addClass(&Class{Obj: tn, Name: name, Doc: doc, Pkg: p})
				}
			case *types.Basic:
				cs := consts[tn]
				str := u.Info()&types.IsString != 0
				if len(cs) == 0 || (!str && u.Info()&types.IsInteger == 0) {
					m.noteMethods(p, named)
					continue
				}
				if !m.claim(p.names, name, o.Name()) {
					continue
				}
				e := &Enum{Obj: tn, Name: name, Doc: doc, Pkg: p, Index: len(m.Enums), Str: str}
				seen := map[string]string{"NAME": "", "VALUE": ""}
				for _, c := range cs {
					if n := m.memberName(tn.Name(), c); m.claim(seen, n, c.Name()) {
						e.Members = append(e.Members, Member{n, literal(c.Val())})
					}
				}
				m.Enums = append(m.Enums, e)
				m.enumOf[tn] = e
			default:
				m.noteMethods(p, named)
			}
		}
	}
	// Interface types a struct implements become its Python base classes.
	for _, c := range m.Classes {
		if c.Iface != nil {
			continue
		}
		for _, i := range m.Classes {
			if i.Iface != nil && types.Implements(types.NewPointer(c.Obj.Type()), i.Iface) {
				c.Bases = append(c.Bases, i)
			}
		}
	}
	// Bases must exist before the classes that use them.
	sort.SliceStable(m.Classes, func(i, j int) bool { return m.Classes[i].Iface != nil && m.Classes[j].Iface == nil })
	for i, c := range m.Classes {
		c.Index = i
	}
}

func (m *Module) addClass(c *Class) {
	c.names = map[string]string{}
	m.Classes = append(m.Classes, c)
	m.classOf[c.Obj] = c
}

func (m *Module) noteMethods(p *Pkg, n *types.Named) {
	for i := 0; i < n.NumMethods(); i++ {
		if f := n.Method(i); f.Exported() {
			m.skip(qual(p, n.Obj())+"."+f.Name(), "%s converts to a plain Python value, which cannot have Go methods", n.Obj().Name())
		}
	}
}

// memberName turns ColorDarkRed of type Color into DARK_RED.
func (m *Module) memberName(typ string, c *types.Const) string {
	if n := m.docs[c.Pos()].dir["name"]; n != "" {
		return n
	}
	if m.opts.GoNames {
		return safe(c.Name())
	}
	n := c.Name()
	if rest := strings.TrimPrefix(n, typ); rest != "" && rest != n && rest[0] >= 'A' && rest[0] <= 'Z' {
		n = rest
	}
	return strings.ToUpper(snake(n))
}

// literal renders a constant as a Python literal.
func literal(v constant.Value) string {
	switch v.Kind() {
	case constant.Bool:
		if constant.BoolVal(v) {
			return "True"
		}
		return "False"
	case constant.String:
		return strconv.QuoteToASCII(constant.StringVal(v))
	case constant.Float:
		f, _ := constant.Float64Val(v)
		s := strconv.FormatFloat(f, 'g', -1, 64)
		if !strings.ContainsAny(s, ".eE") {
			s += ".0"
		}
		return strings.Replace(s, "+Inf", "1e999", 1)
	case constant.Complex:
		re, _ := constant.Float64Val(constant.Real(v))
		im, _ := constant.Float64Val(constant.Imag(v))
		return fmt.Sprintf("%g%+gj", re, im)
	}
	return v.ExactString()
}

var pyConstType = map[constant.Kind]string{constant.Bool: "bool", constant.String: "str",
	constant.Int: "int", constant.Float: "float", constant.Complex: "complex"}

var errorType = types.Universe.Lookup("error").Type()

func (m *Module) collectMembers() {
	for _, c := range m.Classes {
		if c.Iface != nil {
			m.interfaceAdapter(c)
		}
	}
	for _, p := range m.Pkgs {
		for _, o := range m.exported(p) {
			if m.skipped(o) {
				continue
			}
			switch o := o.(type) {
			case *types.Const:
				if n, ok := types.Unalias(o.Type()).(*types.Named); ok && m.enumOf[n.Obj()] != nil {
					continue
				}
				name := strings.ToUpper(m.pyName(o))
				if m.opts.GoNames || m.docs[o.Pos()].dir["name"] != "" {
					name = m.pyName(o)
				}
				v := o.Val()
				if b, ok := o.Type().Underlying().(*types.Basic); ok && b.Info()&types.IsFloat != 0 {
					v = constant.ToFloat(v)
				} else if ok && b.Info()&types.IsInteger != 0 {
					v = constant.ToInt(v)
				}
				lit := literal(v)
				if v.Kind() == constant.Int && b2float(o) {
					lit += ".0"
				}
				if m.claim(p.names, name, o.Name()) {
					typ := pyConstType[v.Kind()]
					if b2float(o) {
						typ = "float"
					}
					m.Consts = append(m.Consts, &Const{Name: name, Literal: lit, PyType: typ, Pkg: p})
				}
			case *types.Var:
				if !types.Identical(o.Type(), errorType) {
					m.skip(qual(p, o), "package variables are not supported; export a function instead")
					continue
				}
				if m.claim(p.names, o.Name(), o.Name()) {
					doc := m.docs[o.Pos()].text
					m.Errors = append(m.Errors, &ErrVar{Name: o.Name(), Doc: doc, Pkg: p, Obj: o})
				}
			case *types.Func:
				m.addFunc(p, o)
			}
		}
	}
	for _, c := range slices.Clone(m.Classes) { // without a Sub that is added meanwhile
		if c != m.Sub {
			m.addMembers(c)
		}
	}
	if m.Sub != nil {
		m.addSubMembers()
	}
}

func b2float(o *types.Const) bool {
	b, ok := o.Type().Underlying().(*types.Basic)
	return ok && b.Info()&types.IsFloat != 0
}

// addFunc binds a package-level function, or makes NewT the constructor of T.
func (m *Module) addFunc(p *Pkg, o *types.Func) {
	sig := o.Type().(*types.Signature)
	if sig.TypeParams().Len() > 0 {
		m.skip(qual(p, o), "generic functions are not supported")
		return
	}
	f := &Func{Go: o.Name(), Pkg: p, Doc: m.docs[o.Pos()].text}
	if !m.finishFunc(f, o, sig, qual(p, o)) {
		return
	}
	if t, ok := strings.CutPrefix(o.Name(), "New"); ok && len(f.Results) == 1 && m.docs[o.Pos()].dir["name"] == "" {
		r := f.Results[0]
		if (r.Kind == KClass) && r.Class.Obj.Name() == t && r.Class.Pkg == p && r.Class.Iface == nil {
			f.Kind, f.Class, f.Name = KindCtor, r.Class, "__init__"
			if !m.asyncAllowed(f, qual(p, o)) {
				return
			}
			r.Class.hasCtor = true
			r.Class.names["__init__"] = o.Name()
			f.Results = nil
			m.Funcs = append(m.Funcs, f)
			return
		}
	}
	f.Name = m.pyName(o)
	if m.asyncAllowed(f, qual(p, o)) && m.claim(p.names, f.Name, o.Name()) {
		m.Funcs = append(m.Funcs, f)
	}
}

// asyncAllowed checks a //py:async directive once the Python name is known.
func (m *Module) asyncAllowed(f *Func, label string) bool {
	if !f.Async {
		return true
	}
	if strings.HasPrefix(f.Name, "__") {
		m.skip(label, "//py:async cannot be used on constructors and special methods")
		return false
	}
	if !f.Ctx && !f.asyncIter() {
		m.Warnings = append(m.Warnings, label+": //py:async without a context.Context parameter; "+
			"cancelling the Python task does not stop it")
	}
	return true
}

// finishFunc converts the signature and applies directives.
func (m *Module) finishFunc(f *Func, o types.Object, sig *types.Signature, label string) bool {
	s, err := m.signature(sig, decode)
	if err != nil {
		m.skip(label, "%s", err)
		return false
	}
	f.Sig = s
	dir := m.docs[o.Pos()].dir
	bad := func(format string, args ...any) bool {
		m.skip(label, format, args...)
		return false
	}
	find := func(name string) *Param {
		for i := range s.Params {
			if s.Params[i].Name == name || s.Params[i].Name == snake(name) {
				return &s.Params[i]
			}
		}
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(dir)) { // so that errors do not vary
		val := dir[key]
		switch key {
		case "name", "skip":
		case "hold-gil":
			f.HoldGIL = true
			if s.Ctx {
				return bad("//py:hold-gil cannot be combined with a context parameter")
			}
			for _, p := range s.Params {
				if p.Type.callsPython() {
					return bad("//py:hold-gil cannot be combined with callbacks")
				}
			}
		case "async":
			f.Async = true
			if _, ok := dir["hold-gil"]; ok {
				return bad("//py:async cannot be combined with //py:hold-gil")
			}
		case "default":
			for _, kv := range splitTop(val, ',') {
				k, v, ok := strings.Cut(kv, "=")
				p := find(strings.TrimSpace(k))
				if !ok || p == nil {
					return bad("//py:default: no parameter matches %q", strings.TrimSpace(kv))
				}
				p.Default = strings.TrimSpace(v)
				if isNamed(p.Type.Go, pyPath, "Full") && !slices.Contains(fullValues, strings.Trim(p.Default, `"'`)) {
					return bad("//py:default: %s must be one of %q", p.Name, fullValues)
				}
			}
		case "borrow", "inout":
			for _, n := range strings.FieldsFunc(val, func(r rune) bool { return r == ' ' || r == ',' }) {
				p := find(n)
				if p == nil || (s.Variadic && p == &s.Params[len(s.Params)-1]) {
					return bad("//py:%s: %q is not a numeric slice parameter", key, n)
				}
				elem := p.Type.Elem
				if p.Type.Kind == KBytes {
					elem = m.mustBasic(types.Typ[types.Uint8])
				} else if p.Type.Kind != KSlice || !elem.packed() {
					return bad("//py:%s: %q is not a numeric slice parameter", key, n)
				}
				kind := KBorrow
				if key == "inout" {
					kind = KInout
				}
				p.Type = m.intern(&Type{Kind: kind, Go: p.Type.Go, Elem: elem})
				f.NoPin = true
			}
		case "return":
			if val != "memoryview" {
				return bad("//py:return: unknown form %q", val)
			}
			n := 0
			for i, r := range s.Results {
				if r.Kind == KSlice && r.Elem.packed() {
					s.Results[i] = m.intern(&Type{Kind: KMemview, Go: r.Go, Elem: r.Elem})
					n++
				} else if r.Kind == KBytes {
					u8 := m.mustBasic(types.Typ[types.Uint8])
					s.Results[i] = m.intern(&Type{Kind: KMemview, Go: r.Go, Elem: u8})
					n++
				}
			}
			if n == 0 {
				return bad("//py:return memoryview: no numeric slice is returned")
			}
		default:
			return bad("unknown directive //py:%s", key)
		}
	}
	seen := false
	for i, p := range s.Params {
		if s.Variadic && i == len(s.Params)-1 {
			break
		}
		if seen && p.Default == "" {
			return bad("parameter %s without a default follows one with a default", p.Name)
		}
		seen = seen || p.Default != ""
	}
	if len(s.Params) > 60 {
		return bad("too many parameters")
	}
	for _, p := range s.Params {
		m.warnCallback(label, "callback "+p.Name, p.Type)
	}
	return true
}

func (m *Module) addMembers(c *Class) {
	label := c.Pkg.Types.Name() + "." + c.Obj.Name()
	var recv types.Type = c.Obj.Type()
	if c.Iface == nil {
		recv = types.NewPointer(recv)
	}
	ms := types.NewMethodSet(recv)
	for i := 0; i < ms.Len(); i++ {
		o := ms.At(i).Obj().(*types.Func)
		if !o.Exported() || m.skipped(o) {
			continue
		}
		f := &Func{Go: o.Name(), Kind: KindMethod, Class: c, Pkg: c.Pkg, Doc: m.docs[o.Pos()].text}
		if !m.finishFunc(f, o, ms.At(i).Type().(*types.Signature), label+"."+o.Name()) {
			continue
		}
		f.Name = m.pyName(o)
		if o.Name() == "String" && len(f.Params) == 0 && len(f.Results) == 1 && f.Results[0].Kind == KStr {
			f.Name = "__str__"
		}
		if m.asyncAllowed(f, label+"."+o.Name()) && m.claim(c.names, f.Name, o.Name()) {
			m.Funcs = append(m.Funcs, f)
		}
	}
	if c.Iface != nil {
		return
	}
	m.addFields(c, c.Obj.Type().Underlying().(*types.Struct), label, map[*types.Struct]bool{})
	if !c.hasCtor {
		f := &Func{Name: "__init__", Kind: KindZero, Class: c, Pkg: c.Pkg, Sig: &Sig{}}
		for _, fd := range c.Fields {
			f.Params = append(f.Params, Param{Name: fd.Name, Type: fd.Type})
		}
		if len(f.Params) > 60 {
			f.Params = f.Params[:60]
		}
		m.Funcs = append(m.Funcs, f)
	}
}

func (m *Module) addFields(c *Class, st *types.Struct, label string, seen map[*types.Struct]bool) {
	if seen[st] {
		return
	}
	seen[st] = true
	var embedded []*types.Struct
	for i := 0; i < st.NumFields(); i++ {
		v := st.Field(i)
		if v.Embedded() {
			t := v.Type()
			if p, ok := t.Underlying().(*types.Pointer); ok {
				t = p.Elem()
			}
			if s, ok := t.Underlying().(*types.Struct); ok {
				embedded = append(embedded, s)
			}
		}
		if !v.Exported() || m.skipped(v) {
			continue
		}
		// Skip fields shadowed by a shallower one.
		if o, _, _ := types.LookupFieldOrMethod(c.Obj.Type(), true, c.Pkg.Types, v.Name()); o != v {
			continue
		}
		t, err := m.classify(v.Type())
		if err == nil {
			err = t.check(encode)
		}
		if err == nil {
			err = t.check(decode)
		}
		if err != nil {
			if !v.Embedded() {
				m.skip(label+"."+v.Name(), "%s", err)
			}
			continue
		}
		name := m.pyName(v)
		if m.claim(c.names, name, v.Name()) {
			c.Fields = append(c.Fields, &Field{Name: name, GoName: v.Name(), Type: t, Doc: m.docs[v.Pos()].text})
			m.warnCallback(label+"."+v.Name(), "callback field", t)
		}
	}
	for _, s := range embedded {
		m.addFields(c, s, label, seen)
	}
}

// interfaceAdapter prepares calling the interface's methods on Python objects.
func (m *Module) interfaceAdapter(c *Class) {
	var out []*Method
	for i := 0; i < c.Iface.NumMethods(); i++ {
		f := c.Iface.Method(i)
		if !f.Exported() {
			return
		}
		s, err := m.signature(f.Type().(*types.Signature), encode)
		if err != nil {
			return
		}
		name := m.pyName(f)
		if f.Name() == "String" && len(s.Params) == 0 && len(s.Results) == 1 && s.Results[0].Kind == KStr {
			name = "__str__"
		}
		out = append(out, &Method{Go: f.Name(), Py: name, Sig: s})
	}
	c.Adapter = out
}
