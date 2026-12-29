package async

import (
	"net/http"
	"sync"
)

type Context struct{}

var _ = func() int {
	go func() { worker() }() // want "untracked goroutine"
	return 0
}()

func unsafe(w http.ResponseWriter, r *http.Request) {
	go func() { println(1) }()                               // want "untracked goroutine"
	go (func() { println(1) })()                             // want "untracked goroutine"
	go func() { defer func() { recover() }(); println(w) }() // want "captures request-scoped"
	go func() { defer func() { recover() }(); println(r) }() // want "captures request-scoped"
	go func() { defer func() { recover() }(); var w http.ResponseWriter; println(w) }()
	// ggo:allow GGO013 deliberate fixture
	go func() { println(r) }() // ggo:allow GGO013 inline only
	go func() { println(2) }() // want "untracked goroutine"
}

func joined(w http.ResponseWriter, r *http.Request, other *Context) {
	var wg, wg2 sync.WaitGroup
	wg.Go(func() { println(w) }) // want "captures request-scoped"
	fn := func() { println(r) }
	wg.Go(fn) // want "captures request-scoped"
	wg.Go(func() { println(other) })
	wg.Add(1)
	go func() { defer wg.Done(); println(1) }()                                // want "untracked goroutine"
	go func() { defer wg2.Done(); defer func() { recover() }(); println(1) }() // want "untracked goroutine"
	wg.Wait()
	go func() { println(2) }() // want "untracked goroutine"
}

func handleReq(*http.Request) {}
func worker()                 {}
func cleanup(any)             {}
func safeRecover()            { recover() }

func fakeRecovery(r *http.Request, ok bool) {
	go func() { go func() { defer func() { recover() }() }() }() // want "untracked goroutine"
	go func() { defer recover() }()                              // want "untracked goroutine"
	go func() { defer cleanup(recover()) }()                     // want "untracked goroutine"
	go func() { worker(); defer func() { recover() }() }()       // want "untracked goroutine"
	go func() {                                                  // want "untracked goroutine"
		if ok {
			defer func() { recover() }()
		}
		worker()
	}()
	go func() { defer safeRecover() }()
	go handleReq(r) // want "captures request-scoped"
	go worker()     // want "untracked goroutine"
}
