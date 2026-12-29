package oneapi

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestSetvarsCaptureCanceledWaiterDoesNotPoisonSnapshot(t *testing.T) {
	cache := setvarsCache{ready: make(chan struct{})}
	started := make(chan struct{})
	release := make(chan struct{})
	testCtx, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(testCtx)
	defer cancel()
	load := func() setvarsSnapshot {
		close(started)
		<-release
		return setvarsSnapshot{root: "fixture", env: []string{"PATH=fixture"}, ok: true}
	}
	waiter := make(chan bool, 1)
	go func() {
		_, _, ok := cache.await(ctx, load)
		waiter <- ok
	}()
	var once sync.Once
	finishCapture := func() { once.Do(func() { close(release) }) }
	defer finishCapture()
	select {
	case <-started:
	case <-testCtx.Done():
		t.Fatal("shared capture did not start")
	}
	cancel()
	select {
	case ok := <-waiter:
		if ok {
			t.Fatal("canceled waiter acquired a snapshot")
		}
	case <-testCtx.Done():
		t.Fatal("canceled waiter blocked on shared capture")
	}
	finishCapture()
	root, env, ok := cache.await(testCtx, load)
	if root != "fixture" || !ok || len(env) != 1 || env[0] != "PATH=fixture" {
		t.Fatalf("next waiter got root %q, env %v, ok=%v", root, env, ok)
	}
}
