//go:build go1.21

// Connects package py to the runtime. Only part of modules that use it.
package main

import (
	"errors"
	"runtime"

	"github.com/blacklap007/nanogopy/py"
)

func init() {
	py.Connect(func(name string) (py.Ref, error) {
		r, _, err := (*pyRef)(nil).Do(py.OpImport, name, nil)
		return r, err
	})
	pyAny = func(c *call, v any) bool {
		o, ok := v.(*py.Object)
		if ok && o == nil {
			c.put(aNil)
		} else if ok {
			c.put(aPy)
			c.pyobj(o)
		}
		return ok
	}
}

func wrapObj(r *pyRef) *py.Object {
	if r == nil {
		return nil // not a non-nil interface holding nil
	}
	return py.Wrap(r)
}

func (c *call) pyobj(o *py.Object) {
	if o == nil {
		c.put(0)
		return
	}
	r, ok := py.Unwrap(o).(*pyRef)
	if !ok {
		panic(convError("not a Python object of this module"))
	}
	c.sendRef(r)
}

// As lets errors.As extract a *py.Error.
func (e *pyError) As(target any) bool {
	t, ok := target.(**py.Error)
	if !ok || e.ref == nil {
		return false
	}
	*t = py.NewError(e, e.ref)
	return true
}

// Do implements py.Ref.
func (r *pyRef) Do(op py.Op, name string, args []any) (out py.Ref, v any, err error) {
	k := new(callback)
	defer k.done()
	defer func() {
		if x := recover(); x != nil {
			ce, ok := x.(convError)
			if !ok {
				panic(x)
			}
			out, v, err = nil, nil, errors.New(string(ce))
		}
	}()
	k.put(uint64(len(args)))
	for _, a := range args {
		k.any(a)
	}
	if r != nil {
		if !r.e.acquire() {
			return nil, nil, py.ErrReleased
		}
		defer runtime.KeepAlive(r)
		defer r.e.drop()
	}
	if err := k.object(r, int(op), name); err != nil {
		return nil, nil, err
	}
	switch op {
	case py.OpValue:
		v = k.getAny()
	case py.OpStr:
		v = k.getStr()
	case py.OpSetAttr:
	default:
		if x := k.getRef(); x != nil {
			if x.loop == nil {
				x.loop = r.eventLoop()
			}
			out = x
		}
	}
	return out, v, nil
}

func (r *pyRef) eventLoop() *pyRef {
	if r == nil {
		return nil
	}
	return r.loop
}

// Release implements py.Ref.
func (r *pyRef) Release() { r.e.release() }

// Same implements py.Ref.
func (r *pyRef) Same(o py.Ref) bool {
	x, ok := o.(*pyRef)
	return ok && x.e.obj == r.e.obj
}
