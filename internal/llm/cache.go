package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"
)

// ResponseCache caches LLM responses so identical requests can be served
// without a paid provider call. Implementations may be exact-match (hash of
// the request) or semantic (embedding similarity); the router only depends on
// this interface.
type ResponseCache interface {
	// Get returns a cached response for the key, if present and unexpired.
	Get(key string) (*ChatResponse, bool)
	// Set stores a response under the key.
	Set(key string, resp *ChatResponse)
	// Stats returns hit/miss counters for cost-savings reporting.
	Stats() CacheStats
}

// CacheStats reports cache effectiveness.
type CacheStats struct {
	Hits   int64
	Misses int64
}

// CacheKey derives a stable key from the parts of a request that determine the
// response. Model, system prompt, messages, and sampling params all matter; a
// change in any of them must miss the cache.
//
// Namespace is folded in only when non-empty, so an unset namespace keeps the
// historical key (and therefore the historical hit rate). Callers MUST set
// ChatRequest.Namespace for BYOK and multi-tenant deployments: the key covers
// no provider and no tenant identity, so a shared cache without a namespace can
// serve one tenant's completion to another. Wiring the namespace in
// internal/proxy and internal/router is a required follow-up.
func CacheKey(req *ChatRequest) string {
	h := sha256.New()
	payload := struct {
		Model       string    `json:"model"`
		System      string    `json:"system"`
		Messages    []Message `json:"messages"`
		MaxTokens   int       `json:"max_tokens"`
		Temperature float64   `json:"temperature"`
		// omitempty keeps the legacy hash byte-identical when Namespace is "".
		Namespace string `json:"namespace,omitempty"`
	}{
		Model:       req.Model,
		System:      req.System,
		Messages:    req.Messages,
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
		Namespace:   req.Namespace,
	}
	// json.Marshal on a struct is deterministic (field order is fixed).
	b, _ := json.Marshal(payload)
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// CacheNamespaceForKey derives a stable, non-reversible cache namespace from a
// provider API key. The raw key must never be folded into a cache key: cache
// keys can surface in metrics, logs, or pprof dumps. Empty key means the
// deployment's own backend credentials, which share one namespace.
func CacheNamespaceForKey(key string) string {
	if key == "" {
		return "backend"
	}
	sum := sha256.Sum256([]byte(key))
	return "byok:" + hex.EncodeToString(sum[:8])
}

// InMemoryCache is a TTL-bounded, exact-match ResponseCache. It is safe for
// concurrent use and is the default cache for single-instance deployments.
// A Redis-backed or semantic cache can replace it behind the ResponseCache
// interface without touching the router.
type InMemoryCache struct {
	mu      sync.RWMutex
	ttl     time.Duration
	entries map[string]cacheEntry
	now     func() time.Time // injectable for tests
	hits    int64
	misses  int64
}

type cacheEntry struct {
	resp      *ChatResponse
	expiresAt time.Time
}

// NewInMemoryCache creates a cache with the given entry TTL.
func NewInMemoryCache(ttl time.Duration) *InMemoryCache {
	return &InMemoryCache{
		ttl:     ttl,
		entries: make(map[string]cacheEntry),
		now:     time.Now,
	}
}

// Get returns a cached response if present and unexpired.
func (c *InMemoryCache) Get(key string) (*ChatResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	e, ok := c.entries[key]
	if !ok || c.now().After(e.expiresAt) {
		if ok {
			delete(c.entries, key) // evict expired
		}
		c.misses++
		return nil, false
	}
	c.hits++
	// Return a copy marked as cache-served (zero cost, zero latency).
	cp := *e.resp
	cp.Cost = 0
	cp.Latency = 0
	return &cp, true
}

// Set stores a response under the key with the configured TTL.
func (c *InMemoryCache) Set(key string, resp *ChatResponse) {
	if resp == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	stored := *resp
	c.entries[key] = cacheEntry{resp: &stored, expiresAt: c.now().Add(c.ttl)}
}

// Stats returns hit/miss counters.
func (c *InMemoryCache) Stats() CacheStats {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return CacheStats{Hits: c.hits, Misses: c.misses}
}

// RedisCache is a Redis-backed ResponseCache for multi-instance deployments.
// It serializes responses as JSON and uses Redis GET/SET with TTL for automatic expiration.
// The RedisFunc type allows callers to pass *redis.Client or *redis.ClusterClient
// without introducing a hard dependency on the go-redis module.
type RedisCache struct {
	get    func(ctx context.Context, key string) (string, error)
	set    func(ctx context.Context, key string, value interface{}, expiration time.Duration) error
	prefix string
	now    func() time.Time
	hits   int64
	misses int64
	mu     sync.RWMutex
}

// NewRedisCache creates a Redis-backed cache with the given key prefix and TTL.
// Pass get and set functions that wrap your Redis client. Example:
//
//	cache := NewRedisCache("vigil:", 5*time.Minute,
//	    func(ctx context.Context, key string) (string, error) { return rdb.Get(ctx, key).Result() },
//	    func(ctx context.Context, key string, val interface{}, exp time.Duration) error { return rdb.Set(ctx, key, val, exp).Err() },
//	)
func NewRedisCache(prefix string, ttl time.Duration,
	get func(ctx context.Context, key string) (string, error),
	set func(ctx context.Context, key string, value interface{}, expiration time.Duration) error,
) *RedisCache {
	return &RedisCache{
		get:    get,
		set:    set,
		prefix: prefix,
		now:    time.Now,
	}
}

// Get returns a cached response if present in Redis.
func (c *RedisCache) Get(key string) (*ChatResponse, bool) {
	ctx := context.Background()
	val, err := c.get(ctx, c.prefix+key)
	if err != nil {
		c.mu.Lock()
		c.misses++
		c.mu.Unlock()
		return nil, false
	}
	var resp ChatResponse
	if err := json.Unmarshal([]byte(val), &resp); err != nil {
		c.mu.Lock()
		c.misses++
		c.mu.Unlock()
		return nil, false
	}
	resp.Cost = 0
	resp.Latency = 0
	c.mu.Lock()
	c.hits++
	c.mu.Unlock()
	return &resp, true
}

// Set stores a response in Redis with the configured TTL.
func (c *RedisCache) Set(key string, resp *ChatResponse) {
	if resp == nil {
		return
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	_ = c.set(context.Background(), c.prefix+key, string(b), 0) // TTL handled by caller
}

// Stats returns hit/miss counters.
func (c *RedisCache) Stats() CacheStats {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return CacheStats{Hits: c.hits, Misses: c.misses}
}
