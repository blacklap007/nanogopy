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
	"math"
	"reflect"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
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
func ngp_release(h C.uint64_t) { dropHandle(uint64(h)) }

//export ngp_live
func ngp_live() C.int64_t {
	handles.mu.Lock()
	defer handles.mu.Unlock()
	return C.int64_t(handles.live)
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
func ngp_unhold(h C.uint64_t) { (*holdBox)(dropHandle(uint64(h))).pin.Unpin() }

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
		c.exc = pe.ref.obj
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
)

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
// returned when the garbage collector finds the pyRef unreachable.
type pyRef struct{ obj unsafe.Pointer }

func newRef(p unsafe.Pointer) *pyRef {
	r := &pyRef{p}
	runtime.AddCleanup(r, func(p unsafe.Pointer) { C.ngp_defer_decref(p) }, p)
	return r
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
	ref *pyRef
	msg string
}

func (e *pyError) Error() string { return e.msg }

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
	C.ngp_callback(r.obj, C.int32_t(id), (*C.uint8_t)(&k.buf[0]), &k.ret)
	runtime.KeepAlive(r)
	if k.box != nil {
		k.box.pin.Unpin()
	}
	k.p = unsafe.Pointer(k.ret.buf)
	if k.ret.failed == 0 {
		return nil
	}
	e := &pyError{msg: "Python callback failed"}
	if k.ret.msg != nil {
		e.msg = C.GoString(k.ret.msg)
	}
	if k.ret.exc != nil {
		e.ref = newRef(k.ret.exc)
	}
	return e
}
func (k *callback) done() { C.ngp_ret_free(&k.ret) }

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
		done <- protect(func() { f(ctx) })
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
	return &iterBox{
		stop: func() { close(quit) },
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
