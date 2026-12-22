//go:build go1.21

// nanogopy Go runtime: handle table, wire format, panics and callbacks.
// This file is the same for every extension; ngp_gen.go supplies the thunks.
package main

/*
#cgo linux LDFLAGS: -ldl -lpthread
#cgo CFLAGS: -O2 -Wall -Wno-unused-function
#include <stdlib.h>
#include "ngp.h"
*/
import "C"

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"reflect"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
	"weak"
)

func main() {}

// ---------------------------------------------------------------- handle table

// Python objects refer to Go values by handle. The table keeps the values
// alive. Lookups are lock-free; C has already checked the type.
const chunkSize = 1024

type chunk [chunkSize]unsafe.Pointer

var handles struct {
	chunks [1 << 16]atomic.Pointer[chunk]
	mu     sync.Mutex
	free   []uint32
	next   uint32
	live   int
}

func newHandle(p unsafe.Pointer) uint64 {
	t := &handles
	t.mu.Lock()
	var i uint32
	if n := len(t.free); n > 0 {
		i = t.free[n-1]
		t.free = t.free[:n-1]
	} else {
		i = t.next
		if i/chunkSize >= uint32(len(t.chunks)) {
			t.mu.Unlock()
			panic("nanogopy: too many live Go objects")
		}
		t.next++
		if i%chunkSize == 0 {
			t.chunks[i/chunkSize].Store(new(chunk))
		}
	}
	atomic.StorePointer(&t.chunks[i/chunkSize].Load()[i%chunkSize], p)
	t.live++
	t.mu.Unlock()
	return uint64(i) + 1
}

func loadHandle(h uint64) unsafe.Pointer {
	if h == 0 {
		return nil
	}
	h--
	return atomic.LoadPointer(&handles.chunks[h/chunkSize].Load()[h%chunkSize])
}

func dropHandle(h uint64) unsafe.Pointer {
	t := &handles
	i := uint32(h - 1)
	t.mu.Lock()
	p := atomic.SwapPointer(&t.chunks[i/chunkSize].Load()[i%chunkSize], nil)
	t.free = append(t.free, i)
	t.live--
	t.mu.Unlock()
	return p
}

//export ngp_release
func ngp_release(h C.uint64_t) {
	crossing()
	dropHandle(uint64(h))
}

//export ngp_live
func ngp_live() C.int64_t {
	handles.mu.Lock()
	defer handles.mu.Unlock()
	return C.int64_t(handles.live)
}

// ----------------------------------------------------------- stall protection

// Go 1.26 and 1.27 have a race between a thread that enters C and one that
// stops the world for garbage collection: the stop can miss that thread and
// then waits for it to come back from C. Here that can mean forever, since the
// thread may be waiting for the GIL while the GIL's holder waits to enter Go.
// The runtime's monitor thread repairs this, but during a stop it sleeps until
// the next timer is due, or for a minute. So keep a timer pending while calls
// go back and forth. An idle module has none.
var guard struct{ armed, used atomic.Bool }

const guardInterval = 20 * time.Millisecond

// crossing must be called before Go code goes (back) to C, where it may block.
func crossing() {
	if !guard.used.Load() {
		guard.used.Store(true)
	}
	if !guard.armed.Load() && guard.armed.CompareAndSwap(false, true) {
		time.AfterFunc(guardInterval, guardTick)
	}
}

func guardTick() {
	if guard.used.Swap(false) {
		time.AfterFunc(guardInterval, guardTick)
		return
	}
	guard.armed.Store(false)
	if guard.used.Load() {
		crossing() // used in between
	}
}

// ------------------------------------------------------------------- dispatch

// call is the state of one C->Go call: a read cursor over the arguments and
// a buffer for the reply. Callbacks use it the other way round.
type call struct {
	p      unsafe.Pointer
	buf    []byte
	status int
	errcls int
	exc    unsafe.Pointer
	box    *holdBox
	noPin  bool // arguments may alias Python memory, so results must be copied
}

// holdBox keeps things alive until C has consumed the reply.
type holdBox struct {
	pin  runtime.Pinner
	keep []any
	refs []*pyRef // acquired by sendRef
}

func (b *holdBox) release() {
	b.pin.Unpin()
	for _, r := range b.refs {
		r.e.drop()
	}
}

func (c *call) holder() *holdBox {
	if c.box == nil {
		c.box = new(holdBox)
	}
	return c.box
}

var callPool = sync.Pool{New: func() any { return new(call) }}

//export ngp_dispatch
func ngp_dispatch(fn C.int32_t, f *C.ngp_frame) {
	crossing()
	c := callPool.Get().(*call)
	*c = call{
		p:      unsafe.Pointer(f.in),
		buf:    unsafe.Slice((*byte)(unsafe.Pointer(f.out)), int(f.out_cap))[:0],
		errcls: -1,
	}
	c.run(int(fn))
	if n := len(c.buf); n > int(f.out_cap) {
		p := C.ngp_alloc(C.size_t(n))
		copy(unsafe.Slice((*byte)(p), n), c.buf)
		f.out = (*C.uint8_t)(p)
	}
	f.status = C.int32_t(c.status)
	f.errcls = C.int32_t(c.errcls)
	f.exc = c.exc
	if c.box != nil {
		f.hold = C.uint64_t(newHandle(unsafe.Pointer(c.box)))
	}
	*c = call{}
	callPool.Put(c)
}

//export ngp_unhold
func ngp_unhold(h C.uint64_t) { (*holdBox)(dropHandle(uint64(h))).release() }

func (c *call) run(fn int) {
	defer c.recover()
	if fn == -1 {
		if !(*iterBox)(loadHandle(c.u64())).advance(c) {
			c.status = C.NGP_STOP
		}
		return
	}
	thunks[fn](c)
}

type convError string // raised as TypeError

// captured carries a panic from a helper goroutine to the calling one.
type captured struct {
	value any
	stack []byte
}

func (c *call) recover() {
	r := recover()
	if r == nil {
		return
	}
	stack := []byte(nil)
	if cp, ok := r.(*captured); ok {
		r, stack = cp.value, cp.stack
	}
	c.buf = c.buf[:0]
	switch r := r.(type) {
	case *pyError:
		c.fail(r)
	case convError:
		c.status = C.NGP_TYPEERR
		c.str(string(r))
	default:
		if stack == nil {
			stack = debug.Stack()
		}
		c.status = C.NGP_PANIC
		c.str(fmt.Sprint(r))
		c.str(string(stack))
	}
}

// fail reports err as the outcome of the call.
func (c *call) fail(err error) {
	c.buf = c.buf[:0]
	var pe *pyError
	if errors.As(err, &pe) && pe.ref != nil {
		c.status = C.NGP_PYEXC
		c.exc = pe.ref.e.obj
		c.holder().keep = append(c.box.keep, pe)
		return
	}
	msg := err.Error()
	c.status = C.NGP_ERROR
	for i, s := range sentinels {
		if *s != nil && errors.Is(err, *s) {
			c.errcls = i
			break
		}
	}
	c.str(msg)
}

// ---------------------------------------------------------------- wire format

func (c *call) u64() uint64 {
	v := *(*uint64)(c.p)
	c.p = unsafe.Add(c.p, 8)
	return v
}
func (c *call) f64() float64 { return math.Float64frombits(c.u64()) }
func (c *call) ptr() unsafe.Pointer {
	p := *(*unsafe.Pointer)(c.p)
	c.p = unsafe.Add(c.p, 8)
	return p
}

// raw returns n elements that live in C memory for the duration of the call.
func (c *call) raw(size uintptr) (unsafe.Pointer, int) {
	n := int(c.u64())
	p := c.ptr()
	if p == nil {
		p = c.p
		c.p = unsafe.Add(p, (uintptr(n)*size+7)&^7)
	}
	return p, n
}
func (c *call) getStr() string {
	p, n := c.raw(1)
	return string(unsafe.Slice((*byte)(p), n))
}
func (c *call) handle() unsafe.Pointer { return loadHandle(c.u64()) }

func getNums[S ~[]T, T any](c *call) S {
	var z T
	p, n := c.raw(unsafe.Sizeof(z))
	s := make(S, n)
	copy(s, unsafe.Slice((*T)(p), n))
	return s
}
func borrowNums[S ~[]T, T any](c *call) S {
	var z T
	p, n := c.raw(unsafe.Sizeof(z))
	return S(unsafe.Slice((*T)(p), n)[:n:n])
}

func (c *call) put(v uint64)   { c.buf = binary.NativeEndian.AppendUint64(c.buf, v) }
func (c *call) putF(v float64) { c.put(math.Float64bits(v)) }
func (c *call) putBool(v bool) {
	if v {
		c.put(1)
	} else {
		c.put(0)
	}
}

// putRaw sends n bytes at p. Large blocks are pinned and read in place by C.
func (c *call) putRaw(count int, p unsafe.Pointer, n int) {
	c.put(uint64(count))
	if n >= 4096 && !c.noPin && c.pin(p) {
		c.put(uint64(uintptr(p)))
		return
	}
	c.put(0)
	if n > 0 {
		c.buf = append(c.buf, unsafe.Slice((*byte)(p), n)...)
	}
	for len(c.buf)%8 != 0 {
		c.buf = append(c.buf, 0)
	}
}
func (c *call) pin(p unsafe.Pointer) (ok bool) {
	defer func() { ok = recover() == nil }() // memory not owned by Go
	c.holder().pin.Pin((*byte)(p))
	return
}
func (c *call) str(s string) { c.putRaw(len(s), unsafe.Pointer(unsafe.StringData(s)), len(s)) }
func putNums[S ~[]T, T any](c *call, s S) {
	var z T
	c.putRaw(len(s), unsafe.Pointer(unsafe.SliceData(s)), len(s)*int(unsafe.Sizeof(z)))
}

// obj sends a pointer to a Go object; Python takes ownership of the handle.
func (c *call) obj(p unsafe.Pointer) {
	if p == nil {
		c.put(0)
	} else {
		c.put(newHandle(p))
	}
	c.put(uint64(uintptr(p)))
}

func (c *call) time(t time.Time) {
	_, off := t.Zone()
	c.put(uint64(t.Unix()))
	c.put(uint64(t.Nanosecond()))
	c.put(uint64(int64(off)))
}
func (c *call) getTime() time.Time {
	s, ns, off := int64(c.u64()), int64(c.u64()), int(int64(c.u64()))
	if off == 0 {
		return time.Unix(s, ns).UTC()
	}
	return time.Unix(s, ns).In(time.FixedZone("", off))
}

// ----------------------------------------------------- dynamically typed values

// Keep in sync with ngp_rt.c.
const (
	aNil = iota
	aBool
	aInt
	aFloat
	aStr
	aBytes
	aList
	aDict
	aObj
	aUint
	aComplex
	aTime
	aDuration
	aPy
)

// pyAny encodes a *py.Object, if the module uses package py.
var pyAny func(c *call, v any) bool

func (c *call) getAny() any {
	switch c.u64() {
	case aBool:
		return c.u64() != 0
	case aInt:
		return int(int64(c.u64()))
	case aUint:
		return c.u64()
	case aFloat:
		return c.f64()
	case aStr:
		return c.getStr()
	case aBytes:
		return getNums[[]byte](c)
	case aTime:
		return c.getTime()
	case aDuration:
		return time.Duration(c.u64())
	case aObj:
		cls := int(c.u64())
		return objectAny(cls, c.handle())
	case aList:
		n := int(c.u64())
		s := make([]any, n)
		for i := 0; i < n; i++ {
			s[i] = c.getAny()
		}
		return s
	case aDict:
		n := int(c.u64())
		keys, vals := make([]any, n), make([]any, n)
		strs := true
		for i := 0; i < n; i++ {
			keys[i] = c.getAny()
			vals[i] = c.getAny()
			_, ok := keys[i].(string)
			strs = strs && ok
		}
		if strs {
			m := make(map[string]any, n)
			for i, k := range keys {
				m[k.(string)] = vals[i]
			}
			return m
		}
		m := make(map[any]any, n)
		for i, k := range keys {
			if !reflect.TypeOf(k).Comparable() {
				panic(convError(fmt.Sprintf("%T cannot be used as a Go map key", k)))
			}
			m[k] = vals[i]
		}
		return m
	}
	return nil
}

func (c *call) any(v any) {
	switch v := v.(type) {
	case nil:
		c.put(aNil)
		return
	case time.Time:
		c.put(aTime)
		c.time(v)
		return
	case time.Duration:
		c.put(aDuration)
		c.put(uint64(v))
		return
	case []byte:
		c.put(aBytes)
		putNums(c, v)
		return
	case error:
		if _, _, ok := anyObject(v); !ok {
			c.put(aStr)
			c.str(v.Error())
			return
		}
	}
	if cls, p, ok := anyObject(v); ok {
		if p == nil {
			c.put(aNil)
			return
		}
		c.put(aObj)
		c.put(uint64(cls))
		c.obj(p)
		return
	}
	if pyAny != nil && pyAny(c, v) {
		return
	}
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.Bool:
		c.put(aBool)
		c.putBool(r.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		c.put(aInt)
		c.put(uint64(r.Int()))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		c.put(aUint)
		c.put(r.Uint())
	case reflect.Float32, reflect.Float64:
		c.put(aFloat)
		c.putF(r.Float())
	case reflect.Complex64, reflect.Complex128:
		c.put(aComplex)
		c.putF(real(r.Complex()))
		c.putF(imag(r.Complex()))
	case reflect.String:
		c.put(aStr)
		c.str(r.String())
	case reflect.Slice, reflect.Array:
		c.put(aList)
		c.put(uint64(r.Len()))
		for i := 0; i < r.Len(); i++ {
			c.any(r.Index(i).Interface())
		}
	case reflect.Map:
		c.put(aDict)
		c.put(uint64(r.Len()))
		for it := r.MapRange(); it.Next(); {
			c.any(it.Key().Interface())
			c.any(it.Value().Interface())
		}
	default:
		if r.Kind() == reflect.Pointer && r.IsNil() {
			c.put(aNil)
			return
		}
		panic(convError(fmt.Sprintf("cannot convert Go value of type %T to Python", v)))
	}
}

// ------------------------------------------------------------ Python callbacks

// pyRef is a reference to a Python object owned by Go. The reference is
// returned when the garbage collector finds the pyRef unreachable, or by an
// explicit release.
type pyRef struct {
	e      *refEntry
	shadow *node // set only while the cross-heap collector runs
}

// refEntry is the ownership record of a pyRef. It outlives the pyRef.
type refEntry struct {
	obj   unsafe.Pointer
	ref   weak.Pointer[pyRef]
	state atomic.Int64 // number of operations in progress, plus closedRef
}

const closedRef = 1 << 62

// Every reference that has not been given back. No Python code runs while mu
// is held.
var refs struct {
	mu  sync.Mutex
	all map[*refEntry]struct{}
}

func newRef(p unsafe.Pointer) *pyRef {
	e := &refEntry{obj: p}
	r := &pyRef{e: e}
	e.ref = weak.Make(r)
	refs.mu.Lock()
	if refs.all == nil {
		refs.all = map[*refEntry]struct{}{}
	}
	refs.all[e] = struct{}{}
	refs.mu.Unlock()
	runtime.AddCleanup(r, (*refEntry).release, e)
	return r
}

// acquire keeps the Python object valid until drop. It fails after release.
func (e *refEntry) acquire() bool {
	for {
		s := e.state.Load()
		if s&closedRef != 0 {
			return false
		}
		if e.state.CompareAndSwap(s, s+1) {
			return true
		}
	}
}
func (e *refEntry) drop() {
	if e.state.Add(-1) == closedRef {
		e.free()
	}
}
func (e *refEntry) release() {
	for {
		s := e.state.Load()
		if s&closedRef != 0 {
			return
		}
		if e.state.CompareAndSwap(s, s|closedRef) {
			if s == 0 {
				e.free()
			}
			return
		}
	}
}
func (e *refEntry) free() {
	refs.mu.Lock()
	delete(refs.all, e)
	refs.mu.Unlock()
	C.ngp_defer_decref(e.obj)
}

// sendRef lets C take its own reference to r's object while it decodes.
func (c *call) sendRef(r *pyRef) {
	if !r.e.acquire() {
		panic(convError("the Python object was released"))
	}
	b := c.holder()
	b.refs = append(b.refs, r)
	c.put(uint64(uintptr(r.e.obj)))
}
func (c *call) getRef() *pyRef {
	if p := c.ptr(); p != nil {
		return newRef(p)
	}
	return nil
}

// pyError is a Python exception travelling through Go code. If it gets back
// to Python, the original exception object is raised again.
type pyError struct {
	ref  *pyRef
	msg  string
	exit bool // Python is shutting down and this goroutine is not serving a call
	is   []error
}

func (e *pyError) Error() string { return e.msg }

// Is makes errors.Is recognize the Go error that the exception stands for.
func (e *pyError) Is(target error) bool {
	for _, x := range e.is {
		if errors.Is(x, target) {
			return true
		}
	}
	return false
}

type callback struct {
	call
	ret C.ngp_ret
}

// invoke calls Python with the encoded arguments, then points the cursor at
// the encoded result.
func (k *callback) invoke(r *pyRef, id int) error {
	if len(k.buf) == 0 {
		k.buf = make([]byte, 8)
	}
	if !r.e.acquire() {
		return errors.New("the Python object was released")
	}
	crossing()
	C.ngp_callback(r.e.obj, C.int32_t(id), (*C.uint8_t)(&k.buf[0]), &k.ret)
	r.e.drop()
	runtime.KeepAlive(r)
	return k.result()
}

// object runs an operation on any Python object; see ngp_object. r may be nil.
func (k *callback) object(r *pyRef, op int, name string) error {
	var target unsafe.Pointer
	if r != nil {
		target = r.e.obj
	}
	s := C.CString(name)
	defer C.free(unsafe.Pointer(s))
	crossing()
	C.ngp_object(target, C.int32_t(op), s, (*C.uint8_t)(&k.buf[0]), &k.ret)
	return k.result()
}

func (k *callback) result() error {
	k.unbox()
	k.p = unsafe.Pointer(k.ret.buf)
	if k.ret.failed == 0 {
		return nil
	}
	e := &pyError{msg: "Python callback failed", exit: k.ret.failed == 2}
	if k.ret.msg != nil {
		e.msg = C.GoString(k.ret.msg)
	}
	if k.ret.exc != nil {
		e.ref = newRef(k.ret.exc)
	}
	if i := k.ret.errcls; i >= 0 && *sentinels[i] != nil {
		e.is = append(e.is, *sentinels[i])
	}
	switch k.ret.builtin {
	case C.NGP_NOTEXIST:
		e.is = append(e.is, fs.ErrNotExist)
	case C.NGP_EXIST:
		e.is = append(e.is, fs.ErrExist)
	case C.NGP_PERMISSION:
		e.is = append(e.is, fs.ErrPermission)
	case C.NGP_TIMEOUT:
		e.is = append(e.is, context.DeadlineExceeded, os.ErrDeadlineExceeded)
	}
	return e
}
func (k *callback) unbox() {
	if k.box != nil {
		k.box.release()
		k.box = nil
	}
}
func (k *callback) done() {
	k.unbox()
	C.ngp_ret_free(&k.ret)
}

// raise reports a failed callback whose Go type has no error result.
func raise(err error) {
	if e, ok := err.(*pyError); ok && e.exit {
		runtime.Goexit() // the process is ending; do not make it crash
	}
	panic(err)
}

// ---------------------------------------------------- cross-heap cycle collector

// See doc/gc.md. C finds the Python objects that only Go keeps alive. Here they
// are mirrored in the Go heap, so that one run of Go's garbage collector
// decides which of them can still be reached.

// node mirrors one Python object.
type node struct {
	out   []*node
	value unsafe.Pointer // what the handle of a wrapper object refers to
}

type probe struct {
	handle uint64
	node   weak.Pointer[node]
}

// snapshot is the list of references C is working on. Guarded by the GIL.
var snapshot []*refEntry

//export ngp_ref_count
func ngp_ref_count() C.int64_t {
	crossing()
	refs.mu.Lock()
	defer refs.mu.Unlock()
	return C.int64_t(len(refs.all))
}

//export ngp_gc_kick
func ngp_gc_kick() { go runtime.GC() }

//export ngp_gc_refs
func ngp_gc_refs(n *C.int64_t) *unsafe.Pointer {
	refs.mu.Lock()
	defer refs.mu.Unlock()
	snapshot = make([]*refEntry, 0, len(refs.all))
	for e := range refs.all {
		snapshot = append(snapshot, e)
	}
	*n = C.int64_t(len(snapshot))
	p := (*unsafe.Pointer)(C.ngp_alloc(C.size_t(8 * len(snapshot))))
	for i, e := range snapshot {
		unsafe.Slice(p, len(snapshot))[i] = e.obj
	}
	return p
}

func slot(h uint64) *unsafe.Pointer {
	h--
	return &handles.chunks[h/chunkSize].Load()[h%chunkSize]
}

// mirror builds the nodes and makes them, instead of the handle table, own the
// Go values. No pointer to a node may remain on the stack after it returns.
//
//go:noinline
func mirror(g *C.ngp_graph) []probe {
	nodes := make([]*node, int(g.nnodes))
	for i := range nodes {
		nodes[i] = new(node) // one by one: a shared array would live or die as a whole
	}
	from, to := unsafe.Slice(g.from, int(g.nedges)), unsafe.Slice(g.to, int(g.nedges))
	for i := range from {
		n := nodes[from[i]]
		n.out = append(n.out, nodes[to[i]])
	}
	for i, x := range unsafe.Slice(g.ref_node, len(snapshot)) {
		if x >= 0 {
			if r := snapshot[i].ref.Value(); r != nil {
				r.shadow = nodes[x]
			}
		}
	}
	var probes []probe
	for i, h := range unsafe.Slice((*uint64)(unsafe.Pointer(g.handle)), len(nodes)) {
		if h != 0 {
			nodes[i].value = atomic.SwapPointer(slot(h), nil)
			probes = append(probes, probe{h, weak.Make(nodes[i])})
		}
	}
	return probes
}

// ngp_gc_run zeroes the handles in g whose Go value was unreachable and gives
// back all references that died. Python stands still because C holds the GIL.
//
//export ngp_gc_run
func ngp_gc_run(g *C.ngp_graph) {
	crossing()
	probes := mirror(g)
	// Not on this thread, which belongs to Python: gopy saw heap corruption then.
	done := make(chan struct{})
	go func() {
		runtime.GC()
		close(done)
	}()
	<-done
	hs := unsafe.Slice((*uint64)(unsafe.Pointer(g.handle)), int(g.nnodes))
	for i, k := 0, 0; i < len(hs); i++ {
		if hs[i] == 0 {
			continue
		}
		p := probes[k]
		k++
		if n := p.node.Value(); n != nil {
			atomic.StorePointer(slot(p.handle), n.value)
		} else {
			dropHandle(p.handle)
			hs[i] = 0
		}
	}
	for _, e := range snapshot {
		if r := e.ref.Value(); r != nil {
			r.shadow = nil
		} else {
			e.release() // before its cleanup gets to run
		}
	}
	snapshot = nil
}

// ------------------------------------------- blocking calls, context, iterators

// recv receives from ch while letting Python handle signals such as Ctrl-C.
func recv[T any](ch <-chan T) (v T, ok bool, exc *pyError) {
	select {
	case v, ok = <-ch:
		return
	default:
	}
	t := time.NewTicker(50 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case v, ok = <-ch:
			return
		case <-t.C:
			if p := C.ngp_check_signals(); p != nil {
				return v, false, &pyError{ref: newRef(p), msg: "interrupted"}
			}
		}
	}
}

// withContext runs f with a context that is cancelled by a Python signal
// handler raising an exception (KeyboardInterrupt).
func (c *call) withContext(f func(context.Context)) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan *captured, 1)
	go func() {
		cp := &captured{value: "Python is shutting down"} // if f ends the goroutine
		defer func() { done <- cp }()
		cp = protect(func() { f(ctx) })
	}()
	cp, _, exc := recv(done)
	if exc != nil {
		cancel()
		<-done
		panic(exc)
	}
	if cp != nil {
		panic(cp)
	}
}

func protect(f func()) (cp *captured) {
	defer func() {
		if r := recover(); r != nil {
			cp = &captured{r, debug.Stack()}
		}
	}()
	f()
	return
}

type iterBox struct {
	mu   sync.Mutex
	next func(*call) bool
	stop func()
	done bool
}

func (b *iterBox) advance(c *call) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return false
	}
	ok := b.next(c)
	b.done = !ok
	return ok
}

//export ngp_iter_close
func ngp_iter_close(h C.uint64_t) {
	if b := (*iterBox)(dropHandle(uint64(h))); b.stop != nil {
		b.stop()
	}
}

func (c *call) iter(b *iterBox) { c.put(newHandle(unsafe.Pointer(b))) }

func iterChan[T any](ch <-chan T, enc func(*call, T)) *iterBox {
	return &iterBox{next: func(c *call) bool {
		v, ok, exc := recv(ch)
		if exc != nil {
			panic(exc)
		}
		if ok {
			enc(c, v)
		}
		return ok
	}}
}

// iterSeq runs a push iterator in its own goroutine, one step per request.
// iter.Pull is not usable here: it ties the iterator to one OS thread.
func iterSeq[T any](seq func(func(T) bool), enc func(*call, T)) *iterBox {
	var (
		req   = make(chan struct{})
		out   = make(chan T)
		quit  = make(chan struct{})
		cp    *captured
		state int // 0 not started, 1 idle, 2 a value was requested, 3 panicked
	)
	produce := func() {
		defer close(out)
		cp = protect(func() {
			seq(func(v T) bool {
				select {
				case out <- v:
				case <-quit:
					return false
				}
				select {
				case <-req:
					return true
				case <-quit:
					return false
				}
			})
		})
	}
	var once sync.Once
	stop := func() { once.Do(func() { close(quit) }) }
	b := &iterBox{
		stop: stop,
		next: func(c *call) bool {
			switch state {
			case 0:
				go produce()
			case 1:
				req <- struct{}{}
			case 3:
				return false
			}
			state = 2
			v, ok, exc := recv(out)
			if exc != nil {
				panic(exc) // the request stays pending
			}
			state = 1
			if ok {
				enc(c, v)
			} else if cp != nil {
				state = 3
				panic(cp)
			}
			return ok
		},
	}
	// The cross-heap collector may free the box without closing it.
	runtime.AddCleanup(b, func(stop func()) { stop() }, stop)
	return b
}

type pair[K, V any] struct {
	k K
	v V
}

func iterSeq2[K, V any](seq func(func(K, V) bool), enc func(*call, pair[K, V])) *iterBox {
	return iterSeq(func(yield func(pair[K, V]) bool) {
		seq(func(k K, v V) bool { return yield(pair[K, V]{k, v}) })
	}, enc)
}
