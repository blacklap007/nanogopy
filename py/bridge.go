package py

import "strings"

// The rest of the package is for the code nanogopy generates. It may change
// at any time.

// Op selects an operation of Ref.Do. Keep in sync with ngp_rt.c.
type Op int

const (
	OpCall Op = iota
	OpGetAttr
	OpSetAttr
	OpValue
	OpStr
	OpImport
	OpAwait
)

// Ref is implemented by the extension module's runtime.
type Ref interface {
	Do(op Op, name string, args []any) (Ref, any, error)
	Release()
	Same(Ref) bool
}

var importer func(name string) (Ref, error)

// Connect is called once, before any other code of the module runs.
func Connect(imp func(name string) (Ref, error)) { importer = imp }

// Wrap returns the Object for r, or nil if r is nil.
func Wrap(r Ref) *Object {
	if r == nil {
		return nil
	}
	return &Object{r}
}

// NewError describes err, which carries the Python exception exc.
func NewError(err error, exc Ref) *Error {
	typ, msg, _ := strings.Cut(err.Error(), ": ")
	return &Error{Type: typ, Message: msg, Exception: Wrap(exc), err: err}
}

// Unwrap is the inverse of Wrap.
func Unwrap(o *Object) Ref {
	if o == nil {
		return nil
	}
	return o.ref
}

// Enter is GoSubscription.__enter__.
func Enter(s *Subscription) *Subscription { return s }

// Exit is GoSubscription.__exit__. An exception of the with block takes
// precedence over one of the callback.
func Exit(s *Subscription, typ, _, _ *Object) error {
	if err := s.Close(); typ == nil {
		return err
	}
	return nil
}
