package app

import (
	"net/http"
	"sync"
)

type requestGate struct {
	next http.Handler

	mu        sync.Mutex
	accepting bool
	active    sync.WaitGroup
}

func newRequestGate(next http.Handler) *requestGate {
	return &requestGate{next: next, accepting: true}
}

func (g *requestGate) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	g.mu.Lock()
	if !g.accepting {
		g.mu.Unlock()
		http.Error(response, "server is shutting down", http.StatusServiceUnavailable)
		return
	}
	g.active.Add(1)
	g.mu.Unlock()
	defer g.active.Done()
	g.next.ServeHTTP(response, request)
}

func (g *requestGate) stopAccepting() {
	g.mu.Lock()
	g.accepting = false
	g.mu.Unlock()
}

func (g *requestGate) wait() {
	g.active.Wait()
}
