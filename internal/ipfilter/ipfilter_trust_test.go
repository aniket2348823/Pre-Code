package ipfilter

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A client-controlled X-Forwarded-For must never decide which IP the rules see
// when the request did not arrive from a trusted proxy.
func TestExtractClientIP_SpoofedXFFFromUntrustedPeerIgnored(t *testing.T) {
	f := NewFilter()
	if err := f.AllowIP("10.1.2.3"); err != nil {
		t.Fatalf("AllowIP: %v", err)
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "203.0.113.9:5555"
	req.Header.Set("X-Forwarded-For", "10.1.2.3")

	ip := f.ExtractClientIP(req)
	if ip == nil || !ip.Equal(net.ParseIP("203.0.113.9")) {
		t.Fatalf("expected peer address 203.0.113.9, got %v", ip)
	}

	// The allow list only permits the spoofed address, so the middleware must
	// reject the request instead of letting the header through.
	rec := httptest.NewRecorder()
	f.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("spoofed XFF bypassed the allow list: got %d, want 403", rec.Code)
	}
}

// Same rule for X-Real-Ip.
func TestExtractClientIP_SpoofedXRealIPFromUntrustedPeerIgnored(t *testing.T) {
	f := NewFilter()
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "203.0.113.9:5555"
	req.Header.Set("X-Real-Ip", "10.1.2.3")

	ip := f.ExtractClientIP(req)
	if ip == nil || !ip.Equal(net.ParseIP("203.0.113.9")) {
		t.Fatalf("expected peer address 203.0.113.9, got %v", ip)
	}
}

// With no trusted proxies configured, forwarding headers are never trusted.
func TestExtractClientIP_NoTrustedProxiesNeverTrustsXFF(t *testing.T) {
	f := NewFilter()
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "192.0.2.10:4444"
	req.Header.Set("X-Forwarded-For", "198.51.100.7")
	req.Header.Set("X-Real-Ip", "198.51.100.8")

	ip := f.ExtractClientIP(req)
	if ip == nil || !ip.Equal(net.ParseIP("192.0.2.10")) {
		t.Fatalf("expected peer address 192.0.2.10, got %v", ip)
	}
}

// A trusted proxy still gets its forwarding headers honoured.
func TestExtractClientIP_TrustedProxyStillHonoured(t *testing.T) {
	f := NewFilter()
	if err := f.AddTrustedProxy("10.0.0.0/8"); err != nil {
		t.Fatalf("AddTrustedProxy: %v", err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.0.0.5:443"
	req.Header.Set("X-Forwarded-For", "203.0.113.77, 10.0.0.5")

	ip := f.ExtractClientIP(req)
	if ip == nil || !ip.Equal(net.ParseIP("203.0.113.77")) {
		t.Fatalf("expected 203.0.113.77 from trusted proxy, got %v", ip)
	}
}

// RemoteAddr without a port (some upstream middleware strips it) still parses.
func TestExtractClientIP_BareRemoteAddr(t *testing.T) {
	f := NewFilter()
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "198.51.100.20"
	if ip := f.ExtractClientIP(req); ip == nil || !ip.Equal(net.ParseIP("198.51.100.20")) {
		t.Fatalf("expected 198.51.100.20, got %v", ip)
	}

	req.RemoteAddr = "2001:db8::5"
	if ip := f.ExtractClientIP(req); ip == nil || !ip.Equal(net.ParseIP("2001:db8::5")) {
		t.Fatalf("expected 2001:db8::5, got %v", ip)
	}
}
