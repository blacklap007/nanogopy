package py

import "testing"

func TestNone(t *testing.T) {
	var o *Object
	if v, err := o.Value(); v != nil || err != nil {
		t.Error(v, err)
	}
	if _, err := o.Call(1); err == nil {
		t.Error("None was called")
	}
	if _, err := o.Weak(); err == nil {
		t.Error("weak reference to None")
	}
	if o.String() != "None" || !o.Is(nil) || Wrap(nil) != nil || Unwrap(nil) != nil {
		t.Error("nil is not None")
	}
	if (*Weak)(nil).Get() != nil {
		t.Error("nil weak reference refers to something")
	}
	o.Release()
	if _, err := As[int](o); err == nil {
		t.Error("None converted to int")
	}
}

func TestOutsidePython(t *testing.T) {
	if _, err := Import("sys"); err == nil {
		t.Error("Import worked without Python")
	}
}
