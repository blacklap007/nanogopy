// Package shapes shows interfaces shared between packages.
package shapes

// Shape has an area.
type Shape interface {
	Area() float64
	Name(prefix string) string
}

// Square implements Shape.
type Square struct{ Side float64 }

func (s *Square) Area() float64        { return s.Side * s.Side }
func (s *Square) Name(p string) string { return p + "square" }

type unit struct{}

func (unit) Area() float64        { return 1 }
func (unit) Name(p string) string { return p + "unit" }

// Unit returns a Shape whose concrete type is not exported.
func Unit() Shape { return unit{} }

// Describe calls both methods.
func Describe(s Shape) string {
	if s == nil {
		return "nil"
	}
	return s.Name("a ")
}

// First returns the first shape.
func First(ss ...Shape) Shape { return ss[0] }
