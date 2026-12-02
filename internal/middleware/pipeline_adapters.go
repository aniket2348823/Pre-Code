package middleware

import (
	"fmt"
	"net/http"

	"github.com/vigilagent/vigilagent/internal/api/contract"
	"github.com/vigilagent/vigilagent/internal/ipfilter"
)

// IPFilterMiddleware adapts an ipfilter.Filter to the
// `func(http.Handler) http.Handler` shape the router's MiddlewareConfig.IPFilter
// field expects. A nil filter is a pass-through so partial configuration cannot
// turn into a nil-pointer panic on the request path.
func IPFilterMiddleware(f *ipfilter.Filter) func(http.Handler) http.Handler {
	if f == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return f.Middleware
}

// NewIPFilter builds an ipfilter.Filter from CIDR lists. An empty allow list
// keeps the filter's default allow-all behaviour; denying always wins.
// trustedProxies are the CIDRs whose X-Forwarded-For entries are skipped.
func NewIPFilter(allow, deny, trustedProxies []string) (*ipfilter.Filter, error) {
	f := ipfilter.NewFilter()
	for _, cidr := range allow {
		if err := f.AllowIP(cidr); err != nil {
			return nil, fmt.Errorf("ipfilter: invalid allow entry %q: %w", cidr, err)
		}
	}
	for _, cidr := range deny {
		if err := f.DenyIP(cidr); err != nil {
			return nil, fmt.Errorf("ipfilter: invalid deny entry %q: %w", cidr, err)
		}
	}
	for _, cidr := range trustedProxies {
		if err := f.AddTrustedProxy(cidr); err != nil {
			return nil, fmt.Errorf("ipfilter: invalid trusted proxy %q: %w", cidr, err)
		}
	}
	return f, nil
}

// WriteRateLimitHeaders emits the contract's X-RateLimit-*/Retry-After headers
// for a rate-limit snapshot. A nil snapshot is a no-op.
func WriteRateLimitHeaders(w http.ResponseWriter, info *contract.RateLimitInfo) {
	if w == nil || info == nil {
		return
	}
	w.Header().Set(contract.HeaderRateLimitLimit, fmt.Sprintf("%d", info.Limit))
	w.Header().Set(contract.HeaderRateLimitRemaining, fmt.Sprintf("%d", info.Remaining))
	if info.ResetUnix > 0 {
		w.Header().Set(contract.HeaderRateLimitReset, fmt.Sprintf("%d", info.ResetUnix))
	}
}
