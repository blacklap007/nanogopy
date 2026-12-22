package py

import (
	"fmt"
	"strings"
)

// Error describes a Python exception. Get it with errors.As from the error of
// a callback or of an Object's method:
//
//	var e *py.Error
//	if errors.As(err, &e) {
//		log.Print(e.Type, e.Traceback())
//	}
//
// To test for a particular error, use errors.Is: it recognizes exceptions of
// the classes that nanogopy makes from the bound package's Err... variables.
// It also takes FileNotFoundError for fs.ErrNotExist, FileExistsError for
// fs.ErrExist, PermissionError for fs.ErrPermission, and TimeoutError for
// both context.DeadlineExceeded and os.ErrDeadlineExceeded.
type Error struct {
	Type      string  // the name of its class, such as "KeyError"
	Message   string  // str(exception)
	Exception *Object // the exception itself
	err       error
}

func (e *Error) Error() string {
	if e.Message == "" {
		return e.Type
	}
	return e.Type + ": " + e.Message
}

// Unwrap returns the error that e was extracted from.
func (e *Error) Unwrap() error { return e.err }

// Traceback returns the text that Python prints for an uncaught exception.
func (e *Error) Traceback() string {
	mod, err := Import("traceback")
	if err != nil {
		return e.Error()
	}
	list, err := mod.CallMethod("format_exception", e.Exception)
	if err != nil {
		return e.Error()
	}
	lines, err := As[[]any](list)
	if err != nil {
		return e.Error()
	}
	var b strings.Builder
	for _, l := range lines {
		fmt.Fprint(&b, l)
	}
	return b.String()
}
