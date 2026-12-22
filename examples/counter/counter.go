// Package counter is a minimal nanogopy example.
package counter

import "errors"

// ErrNegative is returned for a negative step.
var ErrNegative = errors.New("step must not be negative")

// Counter counts things.
type Counter struct {
	Step  int // added on each call
	total int
}

// NewCounter creates a counter.
//
//py:default step=1
func NewCounter(step int) (*Counter, error) {
	if step < 0 {
		return nil, ErrNegative
	}
	return &Counter{Step: step}, nil
}

// Add advances the counter and returns the new total.
func (c *Counter) Add() int {
	c.total += c.Step
	return c.total
}

// Sum adds all values.
func Sum(xs []float64) (total float64) {
	for _, x := range xs {
		total += x
	}
	return
}
