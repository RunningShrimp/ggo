package main

import "net/http"

func bg() {}

func main() {
	go bg()
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		go bg() // want "untracked goroutine"
		_ = w
		_ = r
	})
}
