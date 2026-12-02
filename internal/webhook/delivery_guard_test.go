package webhook

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// --- (d) connect-time SSRF guard -------------------------------------------

// fakeResolver simulates a DNS answer, including a rebinding hostname that
// resolves to the cloud metadata address.
type fakeResolver struct {
	mu    sync.Mutex
	ips   []net.IP
	err   error
	calls int
	hosts []string
}

func (r *fakeResolver) LookupIP(_ context.Context, _, host string) ([]net.IP, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.hosts = append(r.hosts, host)
	if r.err != nil {
		return nil, r.err
	}
	return r.ips, nil
}

func TestSafeDialer_RefusesRebindingPrivateIP(t *testing.T) {
	v := NewSSRFValidator()
	resolver := &fakeResolver{ips: []net.IP{net.ParseIP("169.254.169.254")}}
	d := newSafeDialer(v, resolver)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	conn, err := d.DialContext(ctx, "tcp", "rebind.example:443")
	if err == nil {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatal("dialer accepted a hostname that resolved to 169.254.169.254")
	}
	if conn != nil {
		t.Error("expected nil connection on refusal")
	}
	if !contains(err.Error(), "refused") {
		t.Errorf("expected a refusal error, got %v", err)
	}
	if resolver.calls != 1 {
		t.Errorf("expected exactly 1 resolver call, got %d", resolver.calls)
	}
	if len(resolver.hosts) != 1 || resolver.hosts[0] != "rebind.example" {
		t.Errorf("unexpected resolver hosts: %v", resolver.hosts)
	}
}

func TestSafeDialer_RefusesPrivateRanges(t *testing.T) {
	v := NewSSRFValidator()
	for _, raw := range []string{
		"127.0.0.1", "127.99.1.2", "10.1.2.3", "172.16.5.4", "192.168.1.10",
		"169.254.169.254", "0.0.0.0", "::1", "fe80::1", "fd00::1",
	} {
		t.Run(raw, func(t *testing.T) {
			resolver := &fakeResolver{ips: []net.IP{net.ParseIP(raw)}}
			d := newSafeDialer(v, resolver)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			conn, err := d.DialContext(ctx, "tcp", "hook.example:443")
			if err == nil {
				if conn != nil {
					_ = conn.Close()
				}
				t.Fatalf("dialer accepted private/reserved IP %s", raw)
			}
		})
	}
}

// The net.Dialer.Control hook is the TOCTOU-proof check: it sees the concrete
// address about to be connected to, after resolution, so a second DNS answer
// cannot swap in an internal address.
func TestSafeDialer_ControlRejectsPrivateAddress(t *testing.T) {
	d := newSafeDialer(NewSSRFValidator(), &fakeResolver{})

	for _, addr := range []string{
		"169.254.169.254:80", "127.0.0.1:443", "10.0.0.5:80", "[::1]:443",
	} {
		if err := d.dialer.Control("tcp", addr, nil); err == nil {
			t.Errorf("Control accepted %s", addr)
		}
	}
	if err := d.dialer.Control("tcp", "93.184.216.34:443", nil); err != nil {
		t.Errorf("Control rejected a public address: %v", err)
	}
	if err := d.dialer.Control("tcp", "not-an-ip:443", nil); err == nil {
		t.Error("Control accepted an unparseable address")
	}
}

// End-to-end through http.Client: the transport's guarded dialer must refuse
// the rebinding host before any packet leaves the process.
func TestSafeTransport_BlocksRebindingThroughHTTPClient(t *testing.T) {
	resolver := &fakeResolver{ips: []net.IP{net.ParseIP("169.254.169.254")}}
	client := &http.Client{
		Timeout:   2 * time.Second,
		Transport: newSafeTransport(NewSSRFValidator(), resolver),
	}
	req, err := http.NewRequest(http.MethodPost, "https://rebind.example/hook", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("client reached a host that resolved to the metadata address")
	}
}

func TestNewEngine_UsesGuardedTransport(t *testing.T) {
	e := NewEngine(nil)
	if e.client == nil || e.client.Transport == nil {
		t.Fatal("engine client must have a guarded transport")
	}
	tr, ok := e.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport type %T", e.client.Transport)
	}
	if tr.DialContext == nil {
		t.Fatal("transport must install the guarded DialContext")
	}
}

// --- (e) dead-letter accounting --------------------------------------------

// countingRecorder observes every insert/update the engine issues.
type countingRecorder struct {
	mu      sync.Mutex
	inserts int
	updates int
	errors  []string
	success []bool
	sqls    []string
}

func (c *countingRecorder) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sqls = append(c.sqls, sql)
	switch {
	case contains(sql, "INSERT INTO webhook_deliveries"):
		c.inserts++
		if len(args) >= 4 {
			if s, ok := args[3].(bool); ok {
				c.success = append(c.success, s)
			}
		}
		if len(args) >= 5 {
			if e, ok := args[4].(string); ok {
				c.errors = append(c.errors, e)
			}
		}
	case contains(sql, "last_triggered_at"):
		c.updates++
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (c *countingRecorder) counts() (inserts, updates int, errs []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inserts, c.updates, append([]string(nil), c.errors...)
}

func newCountingEngine(t *testing.T, rec *countingRecorder, client *http.Client, validator *SSRFValidator) *Engine {
	t.Helper()
	return &Engine{
		client:    client,
		maxRetry:  3,
		validator: validator,
		recorder:  rec,
		slots:     make(chan struct{}, 1),
	}
}

// A network-level dead letter must insert exactly one row. Before the fix the
// error path recorded the failure and then fell into recordDeadLetter, which
// recorded it a second time.
func TestDeliver_NetworkDeadLetterWritesOneRow(t *testing.T) {
	rec := &countingRecorder{}
	client := &http.Client{
		Timeout:   2 * time.Second,
		Transport: newSafeTransport(NewSSRFValidator(), nil),
	}
	// validator nil: skip the early ValidateEndpoint UX check so the request
	// reaches the dialer, which is what fails here.
	e := newCountingEngine(t, rec, client, nil)

	ep := &Endpoint{ID: "11111111-1111-1111-1111-111111111111", URL: "https://127.0.0.1:1/hook"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	e.deliver(ctx, ep, Event{ID: "ev1", Type: "scan.completed"}, e.maxRetry)

	inserts, _, errs := rec.counts()
	if inserts != 1 {
		t.Fatalf("dead letter must write exactly 1 delivery row, got %d", inserts)
	}
	if len(errs) != 1 || !contains(errs[0], "DEAD_LETTER:") {
		t.Errorf("expected a single DEAD_LETTER error, got %v", errs)
	}
}

// The HTTP-status dead-letter branch (the one that lacked the return) must also
// write exactly one row.
func TestDeliver_StatusDeadLetterWritesOneRow(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer srv.Close()

	rec := &countingRecorder{}
	e := newCountingEngine(t, rec, srv.Client(), nil)

	ep := &Endpoint{ID: "22222222-2222-2222-2222-222222222222", URL: srv.URL + "/hook"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	e.deliver(ctx, ep, Event{ID: "ev2", Type: "scan.completed"}, e.maxRetry)

	inserts, _, errs := rec.counts()
	if hits != 1 {
		t.Errorf("expected 1 delivery attempt, got %d", hits)
	}
	if inserts != 1 {
		t.Fatalf("dead letter must write exactly 1 delivery row, got %d", inserts)
	}
	if len(errs) != 1 || !contains(errs[0], "DEAD_LETTER:") || !contains(errs[0], "500") {
		t.Errorf("expected a single DEAD_LETTER 500 error, got %v", errs)
	}
}

// Happy path still records exactly one successful row.
func TestDeliver_SuccessWritesOneRow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	rec := &countingRecorder{}
	e := newCountingEngine(t, rec, srv.Client(), nil)

	ep := &Endpoint{ID: "33333333-3333-3333-3333-333333333333", URL: srv.URL + "/hook"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	e.deliver(ctx, ep, Event{ID: "ev3", Type: "scan.completed"}, 0)

	inserts, updates, errs := rec.counts()
	if inserts != 1 {
		t.Fatalf("successful delivery must write exactly 1 row, got %d", inserts)
	}
	if len(errs) != 1 || errs[0] != "" {
		t.Errorf("expected empty error for success, got %v", errs)
	}
	if updates != 1 {
		t.Errorf("expected 1 last_triggered_at update, got %d", updates)
	}
}

func contains(haystack, needle string) bool {
	if len(needle) == 0 {
		return true
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
