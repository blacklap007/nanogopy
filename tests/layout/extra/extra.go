// Package extra is a submodule.
package extra

import "errors"

// ErrExtra is an error of the submodule.
var ErrExtra = errors.New("extra")

// Sizer is implemented by types of other packages.
type Sizer interface{ Size() int }

// Fail returns ErrExtra.
func Fail() error { return ErrExtra }

// Twice returns twice the size.
func Twice(s Sizer) int { return 2 * s.Size() }
