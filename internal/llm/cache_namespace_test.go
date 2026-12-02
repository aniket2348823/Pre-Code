package llm

import (
	"context"
	"sync"
	"testing"
	"time"
)

// nsRecordingProvider captures the ChatRequest the router hands to a provider.
type nsRecordingProvider struct {
	name    string
	mu      sync.Mutex
	lastReq *ChatRequest
}

func (p *nsRecordingProvider) Chat(ctx context.Context, req *ChatRequest) (*ChatResponse, error) {
	p.mu.Lock()
	p.lastReq = req
	p.mu.Unlock()
	return &ChatResponse{Content: "ok", Model: req.Model, Provider: p.name}, nil
}

func (p *nsRecordingProvider) Stream(ctx context.Context, req *ChatRequest) (<-chan *ChatChunk, error) {
	ch := make(chan *ChatChunk, 1)
	ch <- &ChatChunk{Content: "ok", Finish: true}
	close(ch)
	return ch, nil
}

func (p *nsRecordingProvider) HealthCheck(ctx context.Context) error { return nil }
func (p *nsRecordingProvider) Name() string                          { return p.name }

// A cache shared across BYOK routers must not serve one user's completion to
// another. The namespace is derived from the key, so identical prompts under
// different keys must miss.
func TestCacheKey_NamespaceIsolatesTenants(t *testing.T) {
	c := NewInMemoryCache(time.Hour)

	keyA := CacheNamespaceForKey("sk-user-a")
	keyB := CacheNamespaceForKey("sk-user-b")
	backend := CacheNamespaceForKey("")

	if keyA == keyB {
		t.Fatal("different keys must map to different namespaces")
	}
	if keyA == backend || keyB == backend {
		t.Fatal("BYOK namespaces must differ from the backend namespace")
	}
	if CacheNamespaceForKey("sk-user-a") != keyA {
		t.Fatal("namespace must be stable for the same key")
	}
	if CacheNamespaceForKey("") != CacheNamespaceForKey("") {
		t.Fatal("backend namespace must be stable")
	}

	req := &ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "same prompt"}}}

	req.Namespace = keyA
	c.Set(CacheKey(req), &ChatResponse{Content: "answer for A"})

	req.Namespace = keyB
	if _, ok := c.Get(CacheKey(req)); ok {
		t.Fatal("user B must not hit user A's cached completion")
	}

	req.Namespace = keyA
	got, ok := c.Get(CacheKey(req))
	if !ok {
		t.Fatal("same namespace must still hit")
	}
	if got.Content != "answer for A" {
		t.Fatalf("wrong cached body: %q", got.Content)
	}

	// Unset namespace keeps the historical key, so single-tenant deployments
	// keep their hit rate.
	legacy := &ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "same prompt"}}}
	if CacheKey(legacy) == CacheKey(req) {
		t.Fatal("empty namespace must not collide with a namespaced key")
	}
}

// cacheNamespaceFor prefers the org id over the credential namespace so two
// credentials inside one org share entries instead of duplicating them.
func TestModelRouter_CacheNamespaceFor(t *testing.T) {
	r := NewModelRouter(nil)
	r.SetCacheNamespace("byok:abc")

	if got := r.cacheNamespaceFor(&Task{OrgID: "org-1"}); got != "org:org-1" {
		t.Errorf("expected org namespace, got %q", got)
	}
	if got := r.cacheNamespaceFor(&Task{}); got != "byok:abc" {
		t.Errorf("expected credential namespace, got %q", got)
	}
	if got := r.cacheNamespaceFor(nil); got != "byok:abc" {
		t.Errorf("nil task must fall back to credential namespace, got %q", got)
	}

	// The namespace must reach the request the provider sees, otherwise the
	// cache key never changes.
	p := &nsRecordingProvider{name: "openai"}
	r.RegisterProvider("openai", p)
	r.healthMonitor.RecordSuccess("openai", 0)
	if _, err := r.ExecuteWithFailover(context.Background(), &Task{
		ID: "t", Type: "formatting", OrgID: "org-9",
		Messages: []Message{{Role: "user", Content: "hi"}},
	}); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if p.lastReq == nil || p.lastReq.Namespace != "org:org-9" {
		t.Fatalf("namespace not propagated to provider request: %+v", p.lastReq)
	}
}
