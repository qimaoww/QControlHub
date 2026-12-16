//go:build linux

package main

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestShutdownWaitsForInflightHTTP(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	started, release := make(chan struct{}), make(chan struct{})
	draining := make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
			t.Error("request canceled before drain")
		}
	})}
	server.RegisterOnShutdown(func() { close(draining) })
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- serveUntilStopped(ctx, server, func() error { return server.Serve(listener) }, 3*time.Second)
	}()
	response := make(chan int, 1)
	go func() {
		r, err := http.Get("http://" + listener.Addr().String())
		if err != nil {
			response <- 0
			return
		}
		r.Body.Close()
		response <- r.StatusCode
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no active request")
	}
	stop()
	<-draining
	select {
	case err := <-done:
		t.Fatalf("returned before handler finished: %v", err)
	default:
	}
	close(release)
	if status := <-response; status != http.StatusNoContent {
		t.Fatalf("response=%d", status)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
