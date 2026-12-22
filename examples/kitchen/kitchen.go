// Package kitchen uses every feature nanogopy supports. The test suite runs
// against it.
package kitchen

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"runtime"
	"strings"
	"sync"
	"time"

	"nanogopy/examples/kitchen/shapes"
)

// ---- constants, enums, errors

const (
	MaxSize  = 1 << 20
	Pi       = 3.0
	Greeting = "h\u00e9llo \"w\"\n"
	Debug    = true
	BigConst = 1 << 63
)

// Color is an enum.
type Color int

const (
	ColorRed Color = iota
	ColorDarkGreen
	Blue
)

type Level string

const (
	LevelLow  Level = "low"
	LevelHigh Level = "high"
)

// ErrNotFound means the thing is missing.
var ErrNotFound = errors.New("not found")

var Global = 1

// ---- scalars and strings

func Add(a, b int) int                        { return a + b }
func I8(x int8) int8                          { return x }
func U8(x uint8) uint8                        { return x }
func U64(x uint64) uint64                     { return x }
func F32(x float32) float32                   { return x }
func Cplx(x complex128) complex128            { return x * x }
func Not(b bool) bool                         { return !b }
func Echo(s string) string                    { return s }
func EchoBytes(b []byte) []byte               { return b }
func Nothing()                                {}
func Mix(a int, s string) (string, int, bool) { return s, a, a > 0 }
func NextColor(c Color) Color                 { return c + 1 }
func Flip(l Level) Level {
	if l == LevelLow {
		return LevelHigh
	}
	return LevelLow
}

//py:default sep=", "
//py:default times=2
func Join(parts []string, sep string, times int) string {
	return strings.Repeat(strings.Join(parts, sep), times)
}
func Total(first int, rest ...int) int {
	for _, r := range rest {
		first += r
	}
	return first
}
func Concat(parts ...string) string { return strings.Join(parts, "") }

//py:name shout
func ParseHTTPUrl(s string) string { return strings.ToUpper(s) }
func Lambda(lambda int) int        { return lambda }

//py:hold-gil
func Fast(x int) int { return x + 1 }

//py:skip
func Hidden() {}

func Generic[T any](x T) T       { return x }
func TakesChan(c chan int)       {}
func UsesHidden(h hidden) hidden { return h }

type hidden struct{}

// ---- containers

type IntList []int

func Doubled(xs IntList) IntList {
	out := IntList{}
	for _, x := range xs {
		out = append(out, 2*x)
	}
	return out
}
func Scale(xs []float32, k float32) []float32 {
	for i := range xs {
		xs[i] *= k
	}
	return xs
}
func Words(m map[string][]int) map[int][]string {
	out := map[int][]string{}
	for k, vs := range m {
		for _, v := range vs {
			out[v] = append(out[v], k)
		}
	}
	return out
}
func Triple(a [3]int) [3]string {
	return [3]string{fmt.Sprint(a[0]), fmt.Sprint(a[1]), fmt.Sprint(a[2])}
}
func Nested(x [][]string) [][]string { return x }
func NilSlice() []int                { return nil }
func Maybe(x *int) *string {
	if x == nil {
		return nil
	}
	s := fmt.Sprint(*x)
	return &s
}

//py:borrow xs
func BorrowSum(xs []float64) (t float64) {
	for _, x := range xs {
		t += x
	}
	return
}

//py:borrow b
func BorrowTail(b []byte) []byte { return b[1:] }

//py:inout xs
func ScaleInPlace(xs []float64, k float64) {
	for i := range xs {
		xs[i] *= k
	}
}

//py:return memoryview
func Range(n int) []int64 {
	out := make([]int64, n)
	for i := range out {
		out[i] = int64(i)
	}
	return out
}

func Any(x any) any        { return x }
func AnyType(x any) string { return fmt.Sprintf("%T", x) }
func BadAny() any          { return make(chan int) }

// ---- structs

// Point is a plain value.
type Point struct {
	X, Y int
	// Label is optional.
	Label  string
	secret int
}

func (p Point) String() string   { return fmt.Sprintf("(%d, %d)", p.X, p.Y) }
func (p *Point) Move(dx, dy int) { p.X += dx; p.Y += dy }

//py:name __eq__
func (p *Point) Equal(o *Point) bool { return o != nil && *p == *o }

type Base struct{ ID int }

func (b *Base) Describe() string { return fmt.Sprintf("base %d", b.ID) }

// Node embeds Base and nests other types.
type Node struct {
	Base
	Pos   Point
	Next  *Node
	Tags  []string
	Color Color
	Hook  func(int) int
	When  time.Time
	mu    sync.Mutex
}

func NewNode(id int, tags ...string) *Node { return &Node{Base: Base{id}, Tags: tags} }
func (n *Node) Self() *Node                { return n }
func (n *Node) Panic()                     { panic("boom") }
func (n *Node) NilDeref() int              { return n.Next.ID }

//py:name __getitem__
func (n *Node) Tag(i int) (string, error) {
	if i >= len(n.Tags) {
		return "", ErrNotFound
	}
	return n.Tags[i], nil
}

//py:name __len__
func (n *Node) Len() int { return len(n.Tags) }

func Points(n int) []Point {
	out := make([]Point, n)
	for i := range out {
		out[i].X = i
	}
	return out
}
func SumPoints(ps []*Point) (t int) {
	for _, p := range ps {
		t += p.X + p.Y
	}
	return
}
func ByName(ps map[string]Point) map[string]*Point {
	out := map[string]*Point{}
	for k, p := range ps {
		p := p
		out[k] = &p
	}
	return out
}
func IsNil(p *Point) bool { return p == nil }

// ---- interfaces

func Areas(ss []shapes.Shape) (out []float64) {
	for _, s := range ss {
		out = append(out, s.Area())
	}
	return
}
func Same(s shapes.Shape) shapes.Shape { return s }

// ---- errors

func Find(ok bool) (string, error) {
	if ok {
		return "found", nil
	}
	return "", fmt.Errorf("looking: %w", ErrNotFound)
}
func Fail(msg string) error {
	if msg == "" {
		return nil
	}
	return errors.New(msg)
}

// ---- callbacks and closures

func Apply(f func(int, string) string, n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, f(i, "x"))
	}
	return out
}
func Try(f func(*Point) (int, error)) (int, error) { return f(&Point{X: 7}) }
func Swallow(f func() error) string {
	if err := f(); err != nil {
		return err.Error()
	}
	return "ok"
}
func Adder(n int) func(int) int { return func(x int) int { return x + n } }
func Compose(f, g func(int) int) func(int) int {
	return func(x int) int { return g(f(x)) }
}
func Parallel(f func(int) (int, error), n int) (int, error) {
	var wg sync.WaitGroup
	res := make([]int, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		i := i
		wg.Add(1)
		go func() { defer wg.Done(); res[i], errs[i] = f(i) }()
	}
	wg.Wait()
	t := 0
	for _, r := range res {
		t += r
	}
	return t, errors.Join(errs...)
}
func Pick(f func() (Color, []string)) []string { c, s := f(); return append(s, fmt.Sprint(int(c))) }

// ---- iterators, context, time

func Count(n int) iter.Seq[int] {
	return func(yield func(int) bool) {
		for i := 0; i < n; i++ {
			if !yield(i) {
				return
			}
		}
	}
}
func Enumerate(xs []string) iter.Seq2[int, string] {
	return func(yield func(int, string) bool) {
		for i, x := range xs {
			if !yield(i, x) {
				return
			}
		}
	}
}
func PanicSeq() iter.Seq[int] {
	return func(yield func(int) bool) { yield(1); panic("seq") }
}
func Ticks(n int) <-chan int {
	ch := make(chan int)
	go func() {
		defer close(ch)
		for i := 0; i < n; i++ {
			ch <- i
		}
	}()
	return ch
}
func Never() <-chan int { return make(chan int) }
func Wait(ctx context.Context, d time.Duration) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(d):
		return "done", nil
	}
}
func Sleep(d time.Duration)                        { time.Sleep(d) }
func Later(t time.Time, d time.Duration) time.Time { return t.Add(d) }
func Year(t time.Time) int                         { return t.Year() }

// Collect runs the Go garbage collector.
func Collect() { runtime.GC() }

func GoexitPanic(ctx context.Context) { panic(fmt.Sprintf("ctx %v", ctx.Err())) }
