// Package core is the top-level module, although that has another name.
//
//py:root
package core

import (
	"errors"

	"github.com/blacklap007/nanogopy/tests/layout/extra"
)

// ErrCore is an error of the top-level module.
var ErrCore = errors.New("core")

// Level is an enum of the top-level module.
type Level int

// Levels.
const (
	Low  Level = 1
	High Level = 2
)

// Limit is a constant.
const Limit = 7

// Box implements an interface of a submodule.
type Box struct{ N int }

// Size returns N.
func (b *Box) Size() int { return b.N }

// Fail returns ErrCore.
func Fail() error { return ErrCore }

// Raise returns the next level.
func Raise(l Level) Level { return l + 1 }

// Measure uses the interface of the submodule.
func Measure(s extra.Sizer) int { return s.Size() }

// Extra cannot be bound, because the submodule has this name.
func Extra() {}
