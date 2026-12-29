package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A lookup that fails on our side says nothing about the shop.
func TestReachAgain(t *testing.T) {
	timeout := &net.OpError{Op: "dial", Err: &net.DNSError{Err: "i/o timeout", IsTimeout: true}}
	for _, c := range []struct {
		err          error
		fails, asked int
		ok           bool
	}{{timeout, 1, 2, true}, {timeout, 9, 3, false}, {errors.New("bad certificate"), 1, 1, false}} {
		n := 0
		f := newFetcher("test", 0, roundTrip(func(r *http.Request) (*http.Response, error) {
			if n++; n <= c.fails {
				return nil, c.err
			}
			return &http.Response{StatusCode: 200, Body: http.NoBody, Request: r}, nil
		}))
		f.pause = 0
		if _, _, _, err := f.get(context.Background(), "https://s.com/", nil, 9); n != c.asked || (err == nil) != c.ok {
			t.Errorf("%v, failing %d times: asked %d times, %v", c.err, c.fails, n, err)
		}
	}
}
