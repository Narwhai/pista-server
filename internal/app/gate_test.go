package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRequestGateRejectsNewRequestsAndJoinsAcceptedRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	gate := newRequestGate(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		response.WriteHeader(http.StatusNoContent)
	}))

	firstDone := make(chan struct{})
	go func() {
		gate.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/first", nil))
		close(firstDone)
	}()
	<-started
	gate.stopAccepting()

	response := httptest.NewRecorder()
	gate.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/second", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("new request status = %d", response.Code)
	}
	joined := make(chan struct{})
	go func() {
		gate.wait()
		close(joined)
	}()
	select {
	case <-joined:
		t.Fatal("gate joined before accepted request completed")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	select {
	case <-firstDone:
	case <-time.After(time.Second):
		t.Fatal("accepted request did not finish")
	}
	select {
	case <-joined:
	case <-time.After(time.Second):
		t.Fatal("gate did not join accepted request")
	}
}
