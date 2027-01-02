package managed

import (
	"golang.org/x/sync/errgroup"
	"sync"
)

func managed() {
	var wg sync.WaitGroup
	wg.Go(func() { defer func() { _ = recover() }() })
	wg.Add(1)
	go func() { defer wg.Done(); defer func() { recover() }(); println(1) }()
	wg.Wait()
	var g errgroup.Group
	g.Go(func() error { defer func() { _ = recover() }(); return nil })
	go func() {
		defer func() {
			if p := recover(); p != nil {
				println(p)
			}
		}()
	}()
}

func waitForGroup(wg *sync.WaitGroup) {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	<-done
}
