// Package parts uses types of the package that is the top-level module.
package parts

import "github.com/blacklap007/nanogopy/tests/layout/core"

// Bigger returns a box that is one larger.
func Bigger(b *core.Box) *core.Box { return &core.Box{N: b.N + 1} }

// Top returns the highest level.
func Top() core.Level { return core.High }
