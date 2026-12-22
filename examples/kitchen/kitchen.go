// Package kitchen uses every feature nanogopy supports. The test suite runs
// against it.
package kitchen

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/blacklap007/nanogopy/examples/kitchen/shapes"
	"github.com/blacklap007/nanogopy/py"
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

// ---- Python objects owned by Go

// Box holds Python objects in Go fields, and uses them from a goroutine.
type Box struct {
	Obj  *py.Object
	Fn   func(int) (int, error)
	stop chan struct{}
}

// Start calls Fn every millisecond. The goroutine keeps the box alive.
func (b *Box) Start() {
	b.stop = make(chan struct{})
	go func(stop chan struct{}) {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				b.Fn(i)
			}
		}
	}(b.stop)
}

// Stopper returns a function that stops the goroutine without holding the box.
func (b *Box) Stopper() func() { s := b.stop; return func() { close(s) } }

var kept struct {
	sync.Mutex
	fn  func(int) (int, error)
	obj *py.Object
}

// Keep stores callbacks for CallKept, which runs them after Keep has returned.
func Keep(fn func(int) (int, error), obj *py.Object) {
	kept.Lock()
	defer kept.Unlock()
	kept.fn, kept.obj = fn, obj
}
func CallKept(i int) (a int, b any, err error) {
	kept.Lock()
	defer kept.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if a, err = kept.fn(i); err != nil {
			return
		}
		var o *py.Object
		if o, err = kept.obj.Call(i); err == nil {
			b, err = o.Value()
		}
	}()
	<-done
	return
}

func Identity(o *py.Object) *py.Object                                  { return o }
func Objects(os []*py.Object) []*py.Object                              { return os }
func AnyObject(o *py.Object) any                                        { return map[string]any{"o": o} }
func WithObject(f func(*py.Object) *py.Object, o *py.Object) *py.Object { return f(o) }
func IsNone(o *py.Object) bool                                          { return o == nil }
func SameObject(a, b *py.Object) bool                                   { return a.Is(b) }
func Str(o *py.Object) string                                           { return o.String() }
func Value(o *py.Object) (any, error)                                   { return o.Value() }
func AsInt(o *py.Object) (int, error)                                   { return py.As[int](o) }
func Attr(o *py.Object, n string) (*py.Object, error)                   { return o.Attr(n) }
func SetAttr(o *py.Object, n string, v any) error                       { return o.SetAttr(n, v) }
func CallMethod(o *py.Object, n string, args ...any) (*py.Object, error) {
	return o.CallMethod(n, args...)
}
func CallWithChan(o *py.Object) error { _, err := o.Call(make(chan int)); return err }
func PathJoin(xs []string) (string, error) {
	m, err := py.Import("posixpath")
	if err != nil {
		return "", err
	}
	args := make([]any, len(xs))
	for i, x := range xs {
		args[i] = x
	}
	r, err := m.CallMethod("join", args...)
	if err != nil {
		return "", err
	}
	return py.As[string](r)
}

// Released uses o after giving it back.
func Released(o *py.Object) (*py.Object, error) {
	o.Release()
	o.Release()
	if _, err := o.Call(); !errors.Is(err, py.ErrReleased) {
		return nil, fmt.Errorf("got %v", err)
	}
	return o, nil // cannot be returned either
}

// ReleaseRace releases o while other goroutines are calling it.
func ReleaseRace(o *py.Object) (calls int, err error) {
	var wg sync.WaitGroup
	var n atomic.Int64
	bad := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if _, err := o.Call(); err != nil {
					if !errors.Is(err, py.ErrReleased) {
						bad <- err
					}
					return
				}
				n.Add(1)
			}
		}()
	}
	time.Sleep(2 * time.Millisecond)
	o.Release()
	wg.Wait()
	select {
	case err = <-bad:
	default:
	}
	return int(n.Load()), err
}

// WeakGet returns a function that looks up o without keeping it alive.
func WeakGet(o *py.Object) (func() *py.Object, error) {
	w, err := o.Weak()
	if err != nil {
		return nil, err
	}
	return func() *py.Object { return w.Get() }, nil
}

// Hammer calls f from many goroutines, forever.
func Hammer(f func(int) int, o *py.Object) {
	for i := 0; i < 8; i++ {
		go func() {
			for n := 0; ; n++ {
				if i%2 == 0 {
					f(n)
				} else {
					o.Call(n)
				}
			}
		}()
	}
}

// Classify calls cb and tells which Go errors its exception stands for.
func Classify(cb func() error) []string {
	err := cb()
	var out []string
	for _, t := range []struct {
		name string
		err  error
	}{
		{"not found", ErrNotFound}, {"not exist", fs.ErrNotExist}, {"exist", fs.ErrExist},
		{"permission", fs.ErrPermission}, {"context", context.DeadlineExceeded}, {"deadline", os.ErrDeadlineExceeded},
	} {
		if errors.Is(err, t.err) {
			out = append(out, t.name)
		}
	}
	return out
}

// Explain calls fn and describes its exception.
func Explain(fn *py.Object) (typ, msg, traceback string, exc *py.Object) {
	_, err := fn.Call()
	var e *py.Error
	if !errors.As(fmt.Errorf("wrapped: %w", err), &e) {
		return "", "", "", nil
	}
	return e.Type, e.Message, e.Traceback(), e.Exception
}

// Reraise returns the exception of fn to Python as a *py.Error.
func Reraise(fn *py.Object) error {
	_, err := fn.Call()
	var e *py.Error
	if errors.As(err, &e) {
		return fmt.Errorf("wrapped: %w", e)
	}
	return err
}
