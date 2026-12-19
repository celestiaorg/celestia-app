package readiness

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dustin/go-humanize"
	"golang.org/x/net/netutil"
)

// netParams are the network check's duration per direction and pass mark.
type netParams struct {
	duration   time.Duration
	minSuccess float64
}

var defaultNet = netParams{duration: 20 * time.Second, minSuccess: minSuccess}

const (
	minConns      = 8
	connRate      = 32 << 20 // most bytes per second on one connection
	netTimeout    = 10 * time.Second
	leaseTime     = 90 * time.Second
	leaseCooldown = 2 * time.Minute
	leaseBudget   = 150 << 30
)

// Random, so that nothing on the path can compress it.
var noise = func() []byte {
	b := make([]byte, 64<<10)
	_, _ = rand.Read(b)
	return b
}()

var errBusy = errors.New("reference node is busy or has just served this host, try again in a few minutes")

type rateResult struct {
	Result      float64 `json:"result_bytes_per_second"`
	Target      float64 `json:"target_bytes_per_second"`
	FailedConns int     `json:"failed_connections,omitempty"`
	Conns       int     `json:"connections"`
	FirstError  string  `json:"first_error,omitempty"`
	OK          bool    `json:"ok"`
}

type networkResult struct {
	Reference string      `json:"reference"`
	RTT       float64     `json:"rtt_seconds"`
	Download  rateResult  `json:"download"`
	Upload    *rateResult `json:"upload,omitempty"`
}

func (n *networkResult) ok() bool { return n.Download.OK && n.Upload != nil && n.Upload.OK }

type netBench struct {
	client *http.Client
	rtt    time.Duration
	base   string
	p      netParams
}

// checkNetwork receives the validator's ingress from the reference node, then
// sends it its egress, reads at the store check's ratio.
func checkNetwork(ctx context.Context, refURL string, ingress float64, p netParams, out io.Writer) (*networkResult, error) {
	secs := p.duration.Seconds()
	down := ingress
	up := readRatio * down
	if (down+up)*secs > leaseBudget {
		return nil, errors.New("stake too large for the reference node")
	}
	u, err := url.Parse(refURL)
	if err != nil {
		return nil, err
	}
	pingCtx, cancel := context.WithTimeout(ctx, netTimeout)
	defer cancel()
	// The reference node serves one IP at a time, IPv4 only: every connection
	// goes to the same address.
	ips, err := net.DefaultResolver.LookupIP(pingCtx, "ip4", u.Hostname())
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IPv4 address for %s", u.Hostname())
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	addr := net.JoinHostPort(ips[0].String(), port)
	b := netBench{base: "http://" + u.Host, p: p, client: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
		},
	}}}
	defer b.client.CloseIdleConnections()

	res := &networkResult{Reference: refURL}
	rtt := time.Hour
	for range 5 {
		start := time.Now()
		resp, err := b.send(pingCtx, http.MethodGet, "/ping", nil)
		if err != nil {
			return nil, err
		}
		resp.Body.Close()
		rtt = min(rtt, time.Since(start))
	}
	res.RTT, b.rtt = rtt.Seconds(), rtt

	fmt.Fprintf(out, "Network: reference node %s, RTT %.1f ms; receives about %s from it, then sends it about %s\n",
		refURL, res.RTT*1000, humanize.IBytes(uint64(down*secs)), humanize.IBytes(uint64(up*secs)))
	if res.Download, err = b.measure(ctx, "network download", down, false); err != nil {
		return nil, err
	}
	upload, err := b.measure(ctx, "network upload", up, true)
	if err != nil {
		return res, err
	}
	res.Upload = &upload
	return res, nil
}

// measure moves bytes at the target rate and divides what arrived by the time
// until the last connection finished. A path that stalls or drops connections
// gets a lower result, not an error.
func (b netBench) measure(parent context.Context, name string, target float64, upload bool) (rateResult, error) {
	d := b.p.duration
	conns := max(minConns, int(math.Ceil(target/connRate)))
	ctx, cancel := context.WithTimeout(parent, d+netTimeout)
	defer cancel()

	var total atomic.Int64
	errs := make([]error, conns)
	var wg sync.WaitGroup
	start := time.Now()
	for i := range conns {
		wg.Go(func() {
			p := &pacer{start: start, end: start.Add(d), rate: target / float64(conns)}
			n, err := b.transfer(ctx, p, upload)
			total.Add(n)
			errs[i] = err
		})
	}
	wg.Wait()
	errs = slices.DeleteFunc(errs, func(err error) bool { return err == nil })
	switch {
	case parent.Err() != nil:
		return rateResult{}, parent.Err()
	case slices.Contains(errs, errBusy):
		return rateResult{}, errBusy
	case total.Load() == 0 && len(errs) > 0:
		return rateResult{}, fmt.Errorf("%s: %w", name, errs[0])
	}
	elapsed := time.Since(start)
	if upload {
		// The acknowledgement took one more round trip.
		elapsed -= b.rtt
	}
	res := rateResult{Target: target, Result: float64(total.Load()) / max(elapsed, d).Seconds(), Conns: conns, FailedConns: len(errs)}
	if len(errs) > 0 {
		res.FirstError = errs[0].Error()
	}
	res.OK = res.Result >= b.p.minSuccess*target
	return res, nil
}

// transfer returns the bytes that reached the other end on one connection.
func (b netBench) transfer(ctx context.Context, p *pacer, upload bool) (int64, error) {
	if !upload {
		resp, err := b.send(ctx, http.MethodGet, "/down", nil)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		p.src = resp.Body
		_, err = io.Copy(io.Discard, p)
		return p.n.Load(), err
	}
	resp, err := b.send(ctx, http.MethodPost, "/up", p)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	// What the server counted, not what went into the local socket buffer.
	ack, err := io.ReadAll(io.LimitReader(resp.Body, 20))
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(string(ack), 10, 63)
	if err != nil {
		return 0, err
	}
	return min(int64(n), p.n.Load()), nil
}

func (b netBench) send(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, b.base+path, body)
	if err != nil {
		return nil, err
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if resp.StatusCode == http.StatusServiceUnavailable {
			return nil, errBusy
		}
		return nil, fmt.Errorf("reference node: %s", resp.Status)
	}
	return resp, nil
}

// pacer reads from src, or produces noise, on the schedule of its rate. Time
// lost early is caught up later, so the average never exceeds the rate.
type pacer struct {
	src        io.Reader
	start, end time.Time
	rate       float64 // bytes per second
	n          atomic.Int64
	credit     int // bytes that may still move before the next look at the clock
	off        int // in noise
}

func (p *pacer) Read(b []byte) (int, error) {
	if p.credit <= 0 {
		n := float64(p.n.Load())
		due := p.start.Add(time.Duration(n / p.rate * float64(time.Second)))
		if !due.Before(p.end) || !time.Now().Before(p.end) {
			return 0, io.EOF
		}
		time.Sleep(time.Until(due))
		// What the schedule allows 5 ms from now, and never beyond the end.
		until := min(time.Since(p.start)+5*time.Millisecond, p.end.Sub(p.start))
		p.credit = max(int(p.rate*until.Seconds()-n), 1)
	}
	n, err := min(len(b), p.credit), error(nil)
	if p.src != nil {
		n, err = p.src.Read(b[:n])
	} else {
		n = copy(b[:n], noise[p.off:])
		p.off = (p.off + n) % len(noise)
	}
	p.credit -= n
	p.n.Add(int64(n))
	return n, err
}

// lease is the one client IP the reference node serves, for a fixed time and
// number of bytes.
type lease struct {
	ip   string
	end  time.Time
	left atomic.Int64
}

// budgeted charges what it reads, or the noise it produces without a reader,
// to the lease beforehand.
type budgeted struct {
	r   io.Reader
	l   *lease
	off int // in noise
}

func (b *budgeted) Read(p []byte) (int, error) {
	if b.l.left.Add(-int64(len(p))) < 0 {
		return 0, errors.New("lease budget spent")
	}
	n, err := 0, error(nil)
	if b.r != nil {
		n, err = b.r.Read(p)
	} else {
		n = copy(p, noise[b.off:])
		b.off = (b.off + n) % len(noise)
	}
	b.l.left.Add(int64(len(p) - n))
	return n, err
}

type refNode struct {
	mu      sync.Mutex
	cur     *lease
	cooling map[string]time.Time // IPs that had a lease, until they may have another
}

// admit returns the lease of ip if a whole direction of a run still fits in
// it, starting one if none is live.
func (s *refNode) admit(ip string) *lease {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.cur != nil && now.Before(s.cur.end) {
		if s.cur.ip != ip || s.cur.left.Load() <= 0 || s.cur.end.Sub(now) < defaultNet.duration+netTimeout {
			return nil
		}
		return s.cur
	}
	for other, until := range s.cooling {
		if now.After(until) {
			delete(s.cooling, other)
		}
	}
	if _, ok := s.cooling[ip]; ok {
		return nil
	}
	log.Printf("lease start %s", ip)
	s.cur = &lease{ip: ip, end: now.Add(leaseTime)}
	s.cur.left.Store(leaseBudget)
	if s.cooling == nil {
		s.cooling = map[string]time.Time{}
	}
	s.cooling[ip] = s.cur.end.Add(leaseCooldown)
	return s.cur
}

func (s *refNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	up := r.URL.Path == "/up" && r.Method == http.MethodPost
	bodyless := r.Method == http.MethodGet && r.ContentLength == 0
	// A refused request closes the connection: its body is not read.
	w.Header().Set("Connection", "close")
	switch {
	case r.URL.Path == "/ping" && bodyless:
		w.Header().Del("Connection")
		return
	case up, r.URL.Path == "/down" && bodyless:
	default:
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	l := s.admit(ip)
	if l == nil {
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	w.Header().Del("Connection")
	// Nothing of a lease runs past its end.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(l.end)
	if up {
		_ = rc.SetReadDeadline(l.end)
		n, _ := io.Copy(io.Discard, &budgeted{r: r.Body, l: l})
		fmt.Fprint(w, n)
		return
	}
	// Until the client has enough and closes.
	_, _ = io.Copy(w, &budgeted{l: l})
}

// Serve runs the reference node. IPv4 only: a host cannot go around its lease
// with another address of its IPv6 prefix.
func Serve(addr string) error {
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	log.Printf("reference node listening on %s", ln.Addr())
	srv := &http.Server{
		Handler:           &refNode{},
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       5 * time.Second,
	}
	return srv.Serve(netutil.LimitListener(ln, 256))
}
