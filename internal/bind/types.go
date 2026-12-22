package bind

import (
	"fmt"
	"go/types"
	"strings"
)

// Kind matches the K_* constants of the C runtime.
type Kind int

const (
	KBool Kind = iota
	KInt
	KUint
	KFloat
	KComplex
	KStr
	KBytes
	KSlice
	KArray
	KMap
	KClass
	KIface
	KEnum
	KFunc
	KIter
	KTime
	KDuration
	KAny
	KOpt
	KTuple
	KMemview
	KBorrow
	KInout
	KObject // *py.Object
)

const pyPath = "github.com/blacklap007/nanogopy/py"

// fullValues are the constants of type py.Full.
var fullValues = []string{"block", "drop_oldest", "drop_newest"}

var kindNames = [...]string{"K_BOOL", "K_INT", "K_UINT", "K_FLOAT", "K_COMPLEX", "K_STR", "K_BYTES", "K_SLICE",
	"K_ARRAY", "K_MAP", "K_CLASS", "K_IFACE", "K_ENUM", "K_FUNC", "K_ITER", "K_TIME", "K_DURATION", "K_ANY", "K_OPT",
	"K_TUPLE", "K_MEMVIEW", "K_BORROW", "K_INOUT", "K_OBJECT"}

// Type describes how a Go type crosses the language boundary.
type Type struct {
	Kind     Kind
	Go       types.Type // nil for tuples
	Size     int
	Elem     *Type
	Key      *Type
	Items    []*Type
	Class    *Class
	Nilable  bool // KClass: pointer rather than value
	Enum     *Enum
	Sig      *Sig // KFunc
	IterKind string
	Len      int64
	ID       int
	closure  *Func
}

func (t *Type) packed() bool { return t.Kind == KInt || t.Kind == KUint || t.Kind == KFloat }

func (t *Type) callsPython() bool {
	if t == nil {
		return false
	}
	if t.Kind == KFunc || t.Kind == KObject || t.Kind == KIface && t.Class.Adapter != nil {
		return true
	}
	for _, i := range t.Items {
		if i.callsPython() {
			return true
		}
	}
	return t.Elem.callsPython() || t.Key.callsPython()
}

type direction int

const (
	decode direction = iota // Python to Go
	encode                  // Go to Python
)

func (d direction) flip() direction { return 1 - d }

// check reports whether values of t can travel in the given direction.
func (t *Type) check(d direction) error {
	if t == nil {
		return nil
	}
	if t.Kind == KIter && d == decode {
		return fmt.Errorf("%s can only be a result", t.Go)
	}
	if t.Kind == KFunc {
		for _, p := range t.Sig.Params {
			if err := p.Type.check(d.flip()); err != nil {
				return err
			}
		}
		for _, r := range t.Sig.Results {
			if err := r.check(d); err != nil {
				return err
			}
		}
		if d == decode && (t.Sig.Ctx || t.Sig.Variadic) {
			return fmt.Errorf("callback type %s uses a context or variadic parameter", t.Go)
		}
		return nil
	}
	if err := t.Key.check(d); err != nil {
		return err
	}
	return t.Elem.check(d)
}

func (m *Module) intern(t *Type) *Type {
	key := fmt.Sprint(t.Kind, "/")
	if t.Go != nil {
		key += types.TypeString(t.Go, nil)
	}
	for _, i := range t.Items {
		key += fmt.Sprint(i.ID, ",")
	}
	if old := m.types[key]; old != nil {
		return old
	}
	t.ID = len(m.order)
	m.types[key] = t
	m.order = append(m.order, t)
	return t
}

var errRecursive = &Type{}

// signature converts parameters and results. d is the direction in which the
// parameters travel.
func (m *Module) signature(sig *types.Signature, d direction) (*Sig, error) {
	s := &Sig{Variadic: sig.Variadic()}
	n := sig.Params().Len()
	used := map[string]bool{}
	for i := 0; i < n; i++ {
		v := sig.Params().At(i)
		if i == 0 && isNamed(v.Type(), "context", "Context") && !(sig.Variadic() && n == 1) {
			s.Ctx = true
			continue
		}
		t, err := m.classify(v.Type())
		if err == nil {
			err = t.check(d)
		}
		if err != nil {
			return nil, fmt.Errorf("parameter %s: %w", paramLabel(v, i), err)
		}
		if t.Kind != KSlice && s.Variadic && i == n-1 { // ...byte
			t = m.intern(&Type{Kind: KSlice, Go: v.Type(), Elem: m.mustBasic(types.Typ[types.Uint8])})
		}
		name := v.Name()
		if !m.opts.GoNames {
			name = snake(name)
		}
		if name == "" || strings.Trim(name, "_") == "" {
			name = fmt.Sprintf("arg%d", i)
		}
		name = safe(name)
		for used[name] || name == "self" {
			name += "_"
		}
		used[name] = true
		s.Params = append(s.Params, Param{Name: name, Type: t})
	}
	for i := 0; i < sig.Results().Len(); i++ {
		v := sig.Results().At(i)
		if types.Identical(v.Type(), errorType) && i == sig.Results().Len()-1 {
			s.Err = true
			continue
		}
		t, err := m.classify(v.Type())
		if err == nil {
			err = t.check(d.flip())
		}
		if err != nil {
			return nil, fmt.Errorf("result %d: %w", i+1, err)
		}
		s.Results = append(s.Results, t)
	}
	return s, nil
}

func paramLabel(v *types.Var, i int) string {
	if v.Name() != "" {
		return v.Name()
	}
	return fmt.Sprint(i + 1)
}

func isNamed(t types.Type, pkg, name string) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkg && n.Obj().Name() == name
}

func (m *Module) mustBasic(t types.Type) *Type {
	r, err := m.classify(t)
	if err != nil {
		panic(err)
	}
	return r
}

// result combines a function's results into one type; nil means none.
func (m *Module) result(s *Sig) *Type {
	switch len(s.Results) {
	case 0:
		return nil
	case 1:
		return s.Results[0]
	}
	return m.intern(&Type{Kind: KTuple, Items: s.Results})
}

func (m *Module) classify(t types.Type) (*Type, error) {
	t = types.Unalias(t)
	key := "?" + types.TypeString(t, nil)
	switch old := m.types[key]; {
	case old == errRecursive:
		return nil, fmt.Errorf("recursive type %s is not supported", t)
	case old != nil:
		return old, nil
	}
	m.types[key] = errRecursive
	r, err := m.classifyNew(t)
	if err != nil {
		delete(m.types, key)
		return nil, err
	}
	r = m.intern(r)
	m.types[key] = r
	return r, nil
}

func (m *Module) classifyNew(t types.Type) (*Type, error) {
	unsupported := func(why string) (*Type, error) { return nil, fmt.Errorf("%s: %s", t, why) }
	if n, ok := t.(*types.Named); ok {
		o := n.Obj()
		switch {
		case o.Pkg() == nil:
			if o.Name() == "error" {
				return unsupported("error is only supported as the last result")
			}
		case o.Pkg().Path() == "time" && o.Name() == "Time":
			return &Type{Kind: KTime, Go: t}, nil
		case o.Pkg().Path() == "time" && o.Name() == "Duration":
			return &Type{Kind: KDuration, Go: t}, nil
		case o.Pkg().Path() == "iter" && (o.Name() == "Seq" || o.Name() == "Seq2"):
			return m.iterType(t, o.Name(), n)
		case !o.Exported():
			return unsupported("the type is not exported")
		case !m.importable(o.Pkg().Path()):
			return unsupported("the type is in an internal package")
		case o.Pkg().Path() == pyPath && o.Name() == "Object":
			return unsupported("use *py.Object")
		case o.Pkg().Path() == pyPath && o.Name() == "Subscription":
			return unsupported("use *py.Subscription")
		case o.Pkg().Path() == pyPath && o.Name() == "Queue":
			return unsupported("use the *py.Subscription that its method Subscription returns")
		}
		if c := m.classOf[o]; c != nil {
			if c.Iface != nil {
				return &Type{Kind: KIface, Go: t, Class: c}, nil
			}
			return &Type{Kind: KClass, Go: t, Class: c}, nil
		}
		switch u := n.Underlying().(type) {
		case *types.Struct:
			return unsupported("struct type is not part of a bound package")
		case *types.Interface:
			if u.NumMethods() > 0 {
				return unsupported("interface type is not part of a bound package")
			}
		}
		if e := m.enumOf[o]; e != nil {
			b, err := m.classify(n.Underlying())
			if err != nil {
				return nil, err
			}
			return &Type{Kind: KEnum, Go: t, Elem: b, Enum: e}, nil
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return basic(t, u)
	case *types.Pointer:
		if isNamed(u.Elem(), pyPath, "Object") {
			m.UsesPy = true
			return &Type{Kind: KObject, Go: t}, nil
		}
		if isNamed(u.Elem(), pyPath, "Subscription") {
			return m.subscription(u), nil
		}
		e, err := m.classify(u.Elem())
		if err != nil {
			return nil, err
		}
		if e.Kind == KClass && !e.Nilable {
			return &Type{Kind: KClass, Go: t, Class: e.Class, Nilable: true}, nil
		}
		if e.Kind <= KStr || e.Kind == KEnum || e.Kind == KTime || e.Kind == KDuration {
			return &Type{Kind: KOpt, Go: t, Elem: e}, nil
		}
		return unsupported("this kind of pointer is not supported")
	case *types.Slice:
		e, err := m.classify(u.Elem())
		if err != nil {
			return nil, err
		}
		if e.Kind == KUint && e.Size == 1 {
			return &Type{Kind: KBytes, Go: t}, nil
		}
		return &Type{Kind: KSlice, Go: t, Elem: e}, nil
	case *types.Array:
		e, err := m.classify(u.Elem())
		if err != nil {
			return nil, err
		}
		return &Type{Kind: KArray, Go: t, Elem: e, Len: u.Len()}, nil
	case *types.Map:
		k, err := m.classify(u.Key())
		if err != nil {
			return nil, err
		}
		e, err := m.classify(u.Elem())
		if err != nil {
			return nil, err
		}
		if k.Kind == KArray || k.Kind == KOpt || k.Kind == KObject {
			return unsupported("this map key has no hashable Python equivalent")
		}
		return &Type{Kind: KMap, Go: t, Key: k, Elem: e}, nil
	case *types.Chan:
		if u.Dir() != types.RecvOnly {
			return unsupported("only receive-only channels are supported")
		}
		e, err := m.classify(u.Elem())
		if err != nil {
			return nil, err
		}
		return &Type{Kind: KIter, Go: t, Elem: e, IterKind: "chan"}, nil
	case *types.Signature:
		s, err := m.signature(u, encode)
		if err != nil {
			// The function may still work in the other direction.
			if s, err = m.signature(u, decode); err != nil {
				return nil, err
			}
		}
		return &Type{Kind: KFunc, Go: t, Sig: s}, nil
	case *types.Interface:
		if u.NumMethods() == 0 && u.IsMethodSet() {
			return &Type{Kind: KAny, Go: t}, nil
		}
		return unsupported("anonymous interfaces are not supported")
	case *types.Struct:
		return unsupported("anonymous structs are not supported")
	}
	return unsupported("no Python equivalent")
}

func (m *Module) iterType(t types.Type, name string, n *types.Named) (*Type, error) {
	var items []*Type
	for i := 0; i < n.TypeArgs().Len(); i++ {
		e, err := m.classify(n.TypeArgs().At(i))
		if err != nil {
			return nil, err
		}
		if err := e.check(encode); err != nil {
			return nil, err
		}
		items = append(items, e)
	}
	e := items[0]
	if len(items) == 2 {
		e = m.intern(&Type{Kind: KTuple, Items: items})
	}
	return &Type{Kind: KIter, Go: t, Elem: e, IterKind: name}, nil
}

func basic(t types.Type, b *types.Basic) (*Type, error) {
	r := &Type{Go: t}
	switch b.Kind() {
	case types.Bool:
		r.Kind = KBool
	case types.String:
		r.Kind = KStr
	case types.Int8, types.Int16, types.Int32, types.Int64, types.Int:
		r.Kind = KInt
	case types.Uint8, types.Uint16, types.Uint32, types.Uint64, types.Uint, types.Uintptr:
		r.Kind = KUint
	case types.Float32, types.Float64:
		r.Kind = KFloat
	case types.Complex64, types.Complex128:
		r.Kind = KComplex
	default:
		return nil, fmt.Errorf("%s: no Python equivalent", t)
	}
	// All supported targets are 64-bit.
	r.Size = int(types.SizesFor("gc", "amd64").Sizeof(b))
	return r, nil
}

// importable reports whether generated code in the main module may import path.
func (m *Module) importable(path string) bool {
	i := strings.LastIndex("/"+path+"/", "/internal/")
	if i < 0 {
		return true
	}
	root := strings.TrimSuffix(path[:max(i-1, 0)], "/")
	return m.mainPath != "" && (root == m.mainPath || strings.HasPrefix(m.mainPath, root+"/"))
}
