// Package py lets Go code own Python objects.
//
// An *Object can be stored anywhere and used from any goroutine, also long
// after the call that received it has returned:
//
//	func CallLater(fn *py.Object, d time.Duration) {
//		time.AfterFunc(d, func() {
//			if _, err := fn.Call(); err != nil {
//				log.Print(err)
//			}
//		})
//	}
//
// The Python object stays alive for as long as Go can reach the *Object, or
// until Release. Reference cycles that run through both languages are found
// and freed, except on free-threaded Python.
//
// For callbacks with a known signature, an ordinary func parameter does the
// same and needs no import.
//
// Python's None is a nil *Object. Every method may be called on nil.
//
// Each operation takes Python's global lock itself, so it may block while
// other Python code runs. The package has no cgo code; without a module built
// by nanogopy around it, there are no objects and Import fails.
package py

import (
	"errors"
	"fmt"
)

// ErrReleased is returned when an Object is used after Release.
var ErrReleased = errors.New("py: object was released")

// Object is a reference to a Python object, owned by Go.
type Object struct{ ref Ref }

// do runs an operation that has a Python object as its result.
func (o *Object) do(op Op, name string, args []any) (*Object, error) {
	if o == nil {
		return nil, errors.New("py: None does not support this operation")
	}
	r, _, err := o.ref.Do(op, name, args)
	return Wrap(r), err
}

// Call calls the object. Arguments are converted as for `any`; an *Object is
// passed as the Python object it refers to. An exception becomes the error,
// and is raised again unchanged if that error is returned to Python.
func (o *Object) Call(args ...any) (*Object, error) { return o.do(OpCall, "", args) }

// CallMethod calls the named method.
func (o *Object) CallMethod(name string, args ...any) (*Object, error) {
	return o.do(OpCall, name, args)
}

// Await runs an awaitable, such as the result of calling an async function, on
// a Python event loop and waits for its result. It uses the asyncio or trio
// loop that was running when Go received the object, or the object this one
// was obtained from. If the coroutine is cancelled, errors.Is reports the error
// as context.Canceled.
func (o *Object) Await() (*Object, error) { return o.do(OpAwait, "", nil) }

// Attr returns an attribute.
func (o *Object) Attr(name string) (*Object, error) { return o.do(OpGetAttr, name, nil) }

// SetAttr sets an attribute.
func (o *Object) SetAttr(name string, value any) error {
	_, err := o.do(OpSetAttr, name, []any{value})
	return err
}

// Value converts the object to a Go value, as for a parameter of type `any`:
// int, float64, string, []any, map[string]any, a pointer to a bound struct...
// It fails for objects without a Go equivalent.
func (o *Object) Value() (any, error) {
	if o == nil {
		return nil, nil
	}
	_, v, err := o.ref.Do(OpValue, "", nil)
	return v, err
}

// As is Value followed by a type assertion.
func As[T any](o *Object) (T, error) {
	var zero T
	v, err := o.Value()
	if err != nil {
		return zero, err
	}
	t, ok := v.(T)
	if !ok {
		return zero, fmt.Errorf("py: value is %T, not %T", v, zero)
	}
	return t, nil
}

// String returns str(o), or a description of the error.
func (o *Object) String() string {
	if o == nil {
		return "None"
	}
	_, v, err := o.ref.Do(OpStr, "", nil)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return v.(string)
}

// Is reports whether both refer to the same Python object.
func (o *Object) Is(other *Object) bool {
	if o == nil || other == nil {
		return o == other
	}
	return o.ref.Same(other.ref)
}

// Release gives the reference back now instead of when Go's garbage collector
// finds the Object unused. Operations already running in other goroutines
// finish normally; later ones return ErrReleased. Releasing twice is allowed.
func (o *Object) Release() {
	if o != nil {
		o.ref.Release()
	}
}

// Weak returns a reference that does not keep the object alive. It fails for
// types that do not support weak references, such as int and list.
func (o *Object) Weak() (*Weak, error) {
	if o == nil {
		return nil, errors.New("py: cannot create a weak reference to None")
	}
	mod, err := Import("weakref")
	if err != nil {
		return nil, err
	}
	// obj.method creates a new method object each time, so a plain weak
	// reference to one would be dead at once. Refer to its parts instead.
	// Not with weakref.WeakMethod, which can print errors when it is freed.
	if self, err := o.Attr("__self__"); err == nil && self != nil {
		if fn, err := o.Attr("__func__"); err == nil {
			s, err := mod.CallMethod("ref", self)
			if err != nil {
				return nil, err
			}
			f, err := mod.CallMethod("ref", fn)
			if err != nil {
				return nil, err
			}
			return &Weak{ref: s, fn: f}, nil
		}
	}
	r, err := mod.CallMethod("ref", o)
	if err != nil {
		return nil, err
	}
	return &Weak{ref: r}, nil
}

// Weak is a weak reference to a Python object.
type Weak struct {
	ref *Object
	fn  *Object // for bound methods: the function; ref is then the instance
}

// Get returns the object, or nil if it no longer exists.
func (w *Weak) Get() *Object {
	if w == nil {
		return nil
	}
	o, _ := w.ref.Call()
	if w.fn == nil || o == nil {
		return o
	}
	fn, _ := w.fn.Call()
	m, _ := fn.CallMethod("__get__", o)
	return m
}

// Import imports a Python module.
func Import(name string) (*Object, error) {
	if importer == nil {
		return nil, errors.New("py: not running inside a Python extension module")
	}
	r, err := importer(name)
	return Wrap(r), err
}
