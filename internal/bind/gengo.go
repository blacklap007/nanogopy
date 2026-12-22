package bind

import (
	"fmt"
	"go/format"
	"go/types"
	"sort"
	"strings"
)

type goGen struct {
	m       *Module
	imports map[string]string // path -> alias
	thunks  []string
	helpers strings.Builder
	done    map[string]bool
	cbs     []*callbackDesc
	cbIndex map[string]int
}

// callbackDesc describes one way Go calls Python: a callable or a method.
type callbackDesc struct {
	method string
	sig    *Sig
}

func (g *goGen) alias(p *types.Package) string {
	a := g.imports[p.Path()]
	if a == "" {
		a = fmt.Sprintf("p%d", len(g.imports))
		g.imports[p.Path()] = a
	}
	return a
}

func (g *goGen) typ(t types.Type) string { return types.TypeString(t, g.alias) }

func (g *goGen) thunk(body string) int {
	g.thunks = append(g.thunks, body)
	return len(g.thunks) - 1
}

// dec returns an expression reading a t from the call c.
func (g *goGen) dec(t *Type, c string) string {
	switch t.Kind {
	case KBool, KInt, KUint, KFloat, KComplex, KStr, KTime, KDuration:
		raw := map[Kind]string{KBool: "%s.u64() != 0", KInt: "%s.u64()", KUint: "%s.u64()", KFloat: "%s.f64()",
			KComplex: "complex(%[1]s.f64(), %[1]s.f64())", KStr: "%s.getStr()", KTime: "%s.getTime()", KDuration: "%s.u64()"}[t.Kind]
		return fmt.Sprintf("%s(%s)", g.typ(t.Go), fmt.Sprintf(raw, c))
	case KEnum:
		return fmt.Sprintf("%s(%s)", g.typ(t.Go), g.dec(t.Elem, c))
	case KBytes:
		return fmt.Sprintf("getNums[%s](%s)", g.typ(t.Go), c)
	case KBorrow, KInout:
		return fmt.Sprintf("borrowNums[%s](%s)", g.typ(t.Go), c)
	case KClass:
		if t.Nilable {
			return fmt.Sprintf("(%s)(%s.handle())", g.typ(t.Go), c)
		}
		return fmt.Sprintf("*(*%s)(%s.handle())", g.typ(t.Go), c)
	case KAny:
		return c + ".getAny()"
	case KObject:
		return "wrapObj(" + c + ".getRef())"
	}
	if t.Kind == KSlice && t.Elem.packed() {
		return fmt.Sprintf("getNums[%s](%s)", g.typ(t.Go), c)
	}
	name := fmt.Sprintf("d%d", t.ID)
	if !g.done[name] {
		g.done[name] = true
		T := g.typ(t.Go)
		var b string
		switch t.Kind {
		case KSlice:
			b = fmt.Sprintf("n := int(c.u64())\ns := make(%s, n)\nfor i := range s {\ns[i] = %s\n}\nreturn s", T, g.dec(t.Elem, "c"))
		case KArray:
			if t.Elem.packed() {
				b = fmt.Sprintf("copy(a[:], getNums[[]%s](c))\nreturn", g.typ(t.Elem.Go))
			} else {
				b = fmt.Sprintf("c.u64()\nfor i := range a {\na[i] = %s\n}\nreturn", g.dec(t.Elem, "c"))
			}
			fmt.Fprintf(&g.helpers, "func %s(c *call) (a %s) {\n%s\n}\n", name, T, b)
			return name + "(" + c + ")"
		case KMap:
			b = fmt.Sprintf("n := int(c.u64())\nm := make(%s, n)\nfor i := 0; i < n; i++ {\nk := %s\nm[k] = %s\n}\nreturn m",
				T, g.dec(t.Key, "c"), g.dec(t.Elem, "c"))
		case KOpt:
			b = fmt.Sprintf("if c.u64() == 0 {\nreturn nil\n}\nv := %s\nreturn &v", g.dec(t.Elem, "c"))
		case KFunc:
			b = fmt.Sprintf("r := c.getRef()\nif r == nil {\nreturn nil\n}\nreturn func%s", g.callbackBody(t.Sig, "", "r"))
		case KIface:
			b = g.decIface(t, T)
		}
		fmt.Fprintf(&g.helpers, "func %s(c *call) %s {\n%s\n}\n", name, T, b)
	}
	return name + "(" + c + ")"
}

func (g *goGen) decIface(t *Type, T string) string {
	b := "switch c.u64() {\ncase 1:\ncls := int(c.u64())\nv := objectAny(cls, c.handle())\nr, ok := v.(" + T + ")\n" +
		"if !ok {\npanic(convError(typeName(v) + \" does not implement " + t.Class.Name + "\"))\n}\nreturn r\n"
	if t.Class.Adapter != nil {
		b += "case 2:\nreturn &" + g.adapter(t.Class) + "{c.getRef()}\n"
	}
	return b + "}\nreturn nil"
}

// adapter emits a Go type that implements an interface by calling Python.
func (g *goGen) adapter(c *Class) string {
	name := fmt.Sprintf("py%d", c.Index)
	if !g.done[name] {
		g.done[name] = true
		var b strings.Builder
		fmt.Fprintf(&b, "type %s struct{ r *pyRef }\n", name)
		for _, a := range c.Adapter {
			fmt.Fprintf(&b, "func (x *%s) %s%s\n", name, a.Go, g.callbackBody(a.Sig, a.Py, "x.r"))
		}
		g.helpers.WriteString(b.String())
	}
	return name
}

// callbackBody emits the signature and body of a function that calls Python.
func (g *goGen) callbackBody(s *Sig, method, ref string) string {
	var ps, rs []string
	if s.Ctx {
		ps = append(ps, "_ context.Context")
	}
	for i, p := range s.Params {
		T := g.typ(p.Type.Go)
		if s.Variadic && i == len(s.Params)-1 {
			T = "..." + g.typ(p.Type.Go.Underlying().(*types.Slice).Elem())
		}
		ps = append(ps, fmt.Sprintf("a%d %s", i, T))
	}
	for i, r := range s.Results {
		rs = append(rs, fmt.Sprintf("r%d %s", i, g.typ(r.Go)))
	}
	if s.Err {
		rs = append(rs, "err error")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "(%s) (%s) {\nk := new(callback)\ndefer k.done()\n", strings.Join(ps, ", "), strings.Join(rs, ", "))
	for i, p := range s.Params {
		b.WriteString(g.enc(p.Type, "(&k.call)", fmt.Sprintf("a%d", i)))
	}
	id := g.callback(method, s)
	if s.Err {
		fmt.Fprintf(&b, "if err = k.invoke(%s, %d); err != nil {\nreturn\n}\n", ref, id)
	} else {
		fmt.Fprintf(&b, "if e := k.invoke(%s, %d); e != nil {\nraise(e)\n}\n", ref, id)
	}
	for i, r := range s.Results {
		fmt.Fprintf(&b, "r%d = %s\n", i, g.dec(r, "(&k.call)"))
	}
	b.WriteString("return\n}")
	return b.String()
}

func (g *goGen) callback(method string, s *Sig) int {
	key := method + "|"
	for _, p := range s.Params {
		key += fmt.Sprint(p.Type.ID, ",")
	}
	key += "|"
	for _, r := range s.Results {
		key += fmt.Sprint(r.ID, ",")
	}
	if i, ok := g.cbIndex[key]; ok {
		return i
	}
	g.m.result(s)
	g.cbIndex[key] = len(g.cbs)
	g.cbs = append(g.cbs, &callbackDesc{method, s})
	return len(g.cbs) - 1
}

// enc returns statements writing v, an addressable variable, to the call c.
func (g *goGen) enc(t *Type, c, v string) string {
	f := func(format string, args ...any) string { return fmt.Sprintf(format, args...) + "\n" }
	switch t.Kind {
	case KBool:
		return f("%s.putBool(bool(%s))", c, v)
	case KInt, KUint, KDuration:
		return f("%s.put(uint64(%s))", c, v)
	case KFloat:
		return f("%s.putF(float64(%s))", c, v)
	case KComplex:
		return f("%s.putF(float64(real(%s)))", c, v) + f("%s.putF(float64(imag(%s)))", c, v)
	case KStr:
		return f("%s.str(string(%s))", c, v)
	case KTime:
		return f("%s.time(%s)", c, v)
	case KEnum:
		return g.enc(t.Elem, c, v)
	case KBytes, KMemview:
		return f("putNums(%s, %s)", c, v)
	case KClass:
		if t.Nilable {
			return f("%s.obj(unsafe.Pointer(%s))", c, v)
		}
		return f("%s.obj(unsafe.Pointer(&%s))", c, v)
	case KAny:
		return f("%s.any(%s)", c, v)
	case KObject:
		return f("%s.pyobj(%s)", c, v)
	case KTuple:
		panic("tuples are encoded field by field")
	}
	if t.Kind == KSlice && t.Elem.packed() {
		return f("putNums(%s, %s)", c, v)
	}
	if t.Kind == KArray && t.Elem.packed() {
		return f("putNums(%s, %s[:])", c, v)
	}
	name := fmt.Sprintf("e%d", t.ID)
	if !g.done[name] {
		g.done[name] = true
		var b string
		switch t.Kind {
		case KSlice, KArray:
			b = "c.put(uint64(len(v)))\nfor i := range v {\n" + g.enc(t.Elem, "c", "v[i]") + "}\n"
		case KMap:
			b = "c.put(uint64(len(v)))\nfor k, x := range v {\nk, x := k, x\n" + g.enc(t.Key, "c", "k") + g.enc(t.Elem, "c", "x") + "}\n"
		case KOpt:
			b = "if v == nil {\nc.put(0)\nreturn\n}\nc.put(1)\n" + g.enc(t.Elem, "c", "(*v)")
		case KFunc:
			g.closure(t)
			b = "if v == nil {\nc.put(0)\nreturn\n}\nc.put(newHandle(unsafe.Pointer(&v)))\n"
		case KIface:
			b = g.encIface(t)
		case KIter:
			var step string
			if t.Elem.Kind == KTuple {
				ks, vs := t.Elem.Items[0], t.Elem.Items[1]
				step = fmt.Sprintf("func(c *call, v pair[%s, %s]) {\n%s%s}", g.typ(ks.Go), g.typ(vs.Go),
					g.enc(ks, "c", "v.k"), g.enc(vs, "c", "v.v"))
			} else {
				step = fmt.Sprintf("func(c *call, v %s) {\n%s}", g.typ(t.Elem.Go), g.enc(t.Elem, "c", "v"))
			}
			fn := map[string]string{"chan": "iterChan", "Seq": "iterSeq", "Seq2": "iterSeq2"}[t.IterKind]
			b = fmt.Sprintf("if v == nil {\nc.put(0)\nreturn\n}\nc.iter(%s(v, %s))\n", fn, step)
		}
		fmt.Fprintf(&g.helpers, "func %s(c *call, v %s) {\n%s}\n", name, g.typ(t.Go), b)
	}
	return f("%s(%s, %s)", name, c, v)
}

// encIface picks the most specific Python class for an interface value.
func (g *goGen) encIface(t *Type) string {
	T := g.typ(t.Go)
	var b strings.Builder
	b.WriteString("switch x := any(v).(type) {\ncase nil:\nc.put(0)\n")
	if t.Class.Adapter != nil {
		fmt.Fprintf(&b, "case *%s:\nc.put(2)\nc.sendRef(x.r)\n", g.adapter(t.Class))
	}
	for _, c := range g.m.Classes {
		if c.Iface != nil || !types.Implements(types.NewPointer(c.Obj.Type()), t.Class.Iface) {
			continue
		}
		C := g.typ(c.Obj.Type())
		fmt.Fprintf(&b, "case *%s:\nif x == nil {\nc.put(0)\nreturn\n}\nc.put(1)\nc.put(%d)\nc.obj(unsafe.Pointer(x))\n", C, c.Index)
		if types.Implements(c.Obj.Type(), t.Class.Iface) {
			fmt.Fprintf(&b, "case %s:\nc.put(1)\nc.put(%d)\nc.obj(unsafe.Pointer(&x))\n", C, c.Index)
		}
	}
	fmt.Fprintf(&b, "default:\n_ = x\nb := new(%s)\n*b = v\nc.put(1)\nc.put(%d)\nc.obj(unsafe.Pointer(b))\n}\n", T, t.Class.Index)
	return b.String()
}

// closure registers the thunk that calls a func value held by Python.
func (g *goGen) closure(t *Type) {
	if t.closure != nil {
		return
	}
	t.closure = &Func{Sig: t.Sig, Kind: KindClosure, Name: "function", Pkg: g.m.Pkgs[0], Closure: t}
	g.m.Funcs = append(g.m.Funcs, t.closure)
	g.addThunk(t.closure)
}

func (g *goGen) addThunk(f *Func) {
	f.Thunk = g.thunk("") // reserve the slot; nested types may add more
	g.m.result(f.Sig)
	var b strings.Builder
	if f.NoPin {
		b.WriteString("c.noPin = true\n")
	}
	var callee string
	switch f.Kind {
	case KindFunc, KindCtor:
		callee = g.alias(f.Pkg.Types) + "." + f.Go
	case KindZero:
		g.thunks[f.Thunk] = fmt.Sprintf("c.obj(unsafe.Pointer(new(%s)))\n", g.typ(f.Class.Obj.Type()))
		return
	case KindMethod:
		fmt.Fprintf(&b, "x := (*%s)(c.handle())\n", g.typ(f.Class.Obj.Type()))
		callee = "x." + f.Go
		if f.Class.Iface != nil {
			callee = "(*x)." + f.Go
		}
		if f.Helper {
			callee = g.alias(f.Pkg.Types) + "." + f.Go
		}
	case KindClosure:
		fmt.Fprintf(&b, "x := *(*%s)(c.handle())\n", g.typ(f.Closure.Go))
		callee = "x"
	}
	var args []string
	if f.Helper {
		args = append(args, "x")
	}
	if f.Ctx {
		args = append(args, "ctx")
	}
	for i, p := range f.Params {
		fmt.Fprintf(&b, "a%d := %s\n", i, g.dec(p.Type, "c"))
		a := fmt.Sprintf("a%d", i)
		if f.Variadic && i == len(f.Params)-1 {
			a += "..."
		}
		args = append(args, a)
	}
	if f.Ctx {
		with := "withContext"
		if f.asyncIter() {
			with = "iterContext"
		}
		fmt.Fprintf(&b, "c.%s(func(ctx context.Context) {\n", with)
	}
	results := f.Results
	var rs []string
	for i := range results {
		rs = append(rs, fmt.Sprintf("r%d", i))
	}
	if f.Kind == KindCtor {
		rs = append(rs, "r0")
	}
	if f.Err {
		rs = append(rs, "err")
	}
	if len(rs) > 0 {
		b.WriteString(strings.Join(rs, ", ") + " := ")
	}
	fmt.Fprintf(&b, "%s(%s)\n", callee, strings.Join(args, ", "))
	if f.Err {
		b.WriteString("if err != nil {\nc.fail(err)\nreturn\n}\n")
	}
	if f.Kind == KindCtor {
		if f.CtorByValue() {
			b.WriteString("c.obj(unsafe.Pointer(&r0))\n")
		} else {
			b.WriteString("c.obj(unsafe.Pointer(r0))\n")
		}
	}
	for i, r := range results {
		b.WriteString(g.enc(r, "c", fmt.Sprintf("r%d", i)))
	}
	if f.Ctx {
		b.WriteString("})\n")
	}
	g.thunks[f.Thunk] = b.String()
}

// CtorByValue reports whether NewT returns T rather than *T.
func (f *Func) CtorByValue() bool {
	sig := f.Pkg.Types.Scope().Lookup(f.Go).Type().(*types.Signature)
	_, ptr := types.Unalias(sig.Results().At(0).Type()).(*types.Pointer)
	return !ptr
}

type fieldThunks struct{ get, set int }

func (g *goGen) generate() (string, map[*Field]fieldThunks, error) {
	m := g.m
	fields := map[*Field]fieldThunks{}
	for _, f := range append([]*Func(nil), m.Funcs...) {
		g.addThunk(f)
	}
	for _, c := range m.Classes {
		for _, f := range c.Fields {
			recv := fmt.Sprintf("x := (*%s)(c.handle())\n", g.typ(c.Obj.Type()))
			get := g.thunk("")
			if f.ReadOnly {
				g.thunks[get] = recv + "v := x." + f.GoName + "()\n" + g.enc(f.Type, "c", "v")
				fields[f] = fieldThunks{get, -1}
				continue
			}
			g.thunks[get] = recv + g.enc(f.Type, "c", "x."+f.GoName)
			set := g.thunk("")
			g.thunks[set] = recv + fmt.Sprintf("x.%s = %s\n", f.GoName, g.dec(f.Type, "c"))
			fields[f] = fieldThunks{get, set}
		}
	}

	var body strings.Builder
	body.WriteString("var thunks = [...]func(*call){\n")
	for i := range g.thunks {
		fmt.Fprintf(&body, "t%d,\n", i)
	}
	body.WriteString("}\n\nvar sentinels = [...]*error{\n")
	for _, e := range m.Errors {
		fmt.Fprintf(&body, "&%s.%s,\n", g.alias(e.Pkg.Types), e.Obj.Name())
	}
	body.WriteString("}\n\nfunc typeName(v any) string { return reflect.TypeOf(v).String() }\n\n")
	body.WriteString("// objectAny returns the Go value behind a Python object of the given class.\n" +
		"func objectAny(cls int, p unsafe.Pointer) any {\nswitch cls {\n")
	for _, c := range m.Classes {
		T := g.typ(c.Obj.Type())
		if c.Iface != nil {
			fmt.Fprintf(&body, "case %d:\nreturn *(*%s)(p)\n", c.Index, T)
		} else {
			fmt.Fprintf(&body, "case %d:\nreturn (*%s)(p)\n", c.Index, T)
		}
	}
	body.WriteString("}\nreturn nil\n}\n\n// anyObject is the inverse of objectAny.\n" +
		"func anyObject(v any) (cls int, p unsafe.Pointer, ok bool) {\nswitch v := v.(type) {\n")
	for _, c := range m.Classes {
		if c.Iface == nil {
			T := g.typ(c.Obj.Type())
			fmt.Fprintf(&body, "case *%s:\nreturn %d, unsafe.Pointer(v), true\ncase %s:\nreturn %d, unsafe.Pointer(&v), true\n",
				T, c.Index, T, c.Index)
		}
	}
	body.WriteString("default:\n_ = v\n}\nreturn 0, nil, false\n}\n\n")
	body.WriteString(g.helpers.String())
	for i, t := range g.thunks {
		fmt.Fprintf(&body, "\nfunc t%d(c *call) {\n%s}\n", i, t)
	}

	var out strings.Builder
	out.WriteString("//go:build go1.21\n\n// Code generated by nanogopy. DO NOT EDIT.\n\npackage main\n\nimport (\n\"context\"\n\"reflect\"\n\"unsafe\"\n")
	var paths []string
	for p := range g.imports {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		fmt.Fprintf(&out, "%s %q\n", g.imports[p], p)
	}
	out.WriteString(")\n\nvar _ context.Context\nvar _ unsafe.Pointer\n")
	out.WriteString(body.String())
	src, err := format.Source([]byte(out.String()))
	if err != nil {
		return out.String(), nil, fmt.Errorf("internal error: generated code is invalid: %w", err)
	}
	return string(src), fields, nil
}
