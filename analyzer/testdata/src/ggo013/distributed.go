package async

import (
	"github.com/RunningShrimp/ggo/core/httpx"
	"sync"
)

type Context struct{}

func unsafe(c *httpx.Context) {
	go func() { println(1) }()                               // want "untracked goroutine"
	go func() { defer func() { recover() }(); println(c) }() // want "pooled.*Context"
	go func() { defer func() { recover() }(); var c *httpx.Context; println(c) }()
	// ggo:allow GGO013 deliberate fixture
	go func() { println(c) }()
}
func joined(c *httpx.Context, other *Context) {
	var wg sync.WaitGroup
	wg.Go(func() { println(c) }) // want "pooled.*Context"
	wg.Go(func() { println(other) })
	wg.Wait()
	go func() { println(2) }() // want "untracked goroutine"
}

func fakeRecovery() {
	go func() { go func() { defer func() { recover() }() }() }() // want "untracked goroutine"
}
