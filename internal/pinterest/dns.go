package pinterest

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	dnsTypeA    uint16 = 1
	dnsTypeAAAA uint16 = 28

	defaultDNSTimeout    = 5 * time.Second
	happyEyeballsStagger = 150 * time.Millisecond
)

// IPResolver resolves hostnames to IP addresses.
type IPResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// NewResolver parses a DNS server setting into an IPResolver.
// Empty spec returns nil so callers fall back to net.DefaultResolver.
// Supported specs: https://... (RFC 8484 DoH), udp://host[:port], tcp://host[:port], or host[:port].
func NewResolver(spec string, timeout time.Duration) (IPResolver, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return nil, nil
	}

	if timeout <= 0 || timeout > defaultDNSTimeout {
		timeout = defaultDNSTimeout
	}

	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return nil, newError(CodeValidationError, "invalid dns server url", 0, "", "", err)
		}
		switch strings.ToLower(u.Scheme) {
		case "https":
			if strings.TrimSpace(u.Hostname()) == "" {
				return nil, newError(CodeValidationError, "dns url must include a host", 0, "", "", nil)
			}
			return newDoHResolver(u.String(), timeout), nil
		case "udp", "tcp":
			if strings.TrimSpace(u.Host) == "" {
				return nil, newError(CodeValidationError, "dns url must include a host", 0, "", "", nil)
			}
			target, err := normalizeDNSHostPort(u.Host)
			if err != nil {
				return nil, err
			}
			return newPlainDNSResolver(strings.ToLower(u.Scheme), target, timeout), nil
		default:
			return nil, newError(CodeValidationError, fmt.Sprintf("unsupported dns scheme %q", u.Scheme), 0, "", "", nil)
		}
	}

	target, err := normalizeDNSHostPort(trimmed)
	if err != nil {
		return nil, err
	}
	return newPlainDNSResolver("udp", target, timeout), nil
}

func normalizeDNSHostPort(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", newError(CodeValidationError, "dns server address is empty", 0, "", "", nil)
	}
	if ip := net.ParseIP(strings.Trim(raw, "[]")); ip != nil {
		return net.JoinHostPort(ip.String(), "53"), nil
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		// No port supplied for a hostname.
		if strings.Contains(raw, ":") || strings.ContainsAny(raw, "/\\ ") {
			return "", newError(CodeValidationError, "invalid dns server address", 0, "", "", err)
		}
		return net.JoinHostPort(raw, "53"), nil
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return "", newError(CodeValidationError, "dns server host is empty", 0, "", "", nil)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return "", newError(CodeValidationError, "invalid dns server port", 0, "", "", err)
	}
	return net.JoinHostPort(host, port), nil
}

func newPlainDNSResolver(network, target string, timeout time.Duration) *net.Resolver {
	dialer := &net.Dialer{Timeout: timeout}
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, target)
		},
	}
}

// DoHResolver resolves hostnames using RFC 8484 DNS-over-HTTPS wire-format POST requests.
type DoHResolver struct {
	endpoint string
	timeout  time.Duration
	client   *http.Client
}

func newDoHResolver(endpoint string, timeout time.Duration) *DoHResolver {
	if timeout <= 0 {
		timeout = defaultDNSTimeout
	}
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		ForceAttemptHTTP2:     true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		DialContext:           dialer.DialContext,
	}
	return &DoHResolver{
		endpoint: endpoint,
		timeout:  timeout,
		client: &http.Client{
			Timeout:   timeout,
			Transport: transport,
		},
	}
}

// LookupIPAddr resolves A and AAAA records concurrently via DoH.
func (r *DoHResolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	trimmed := strings.TrimSpace(host)
	if ip := net.ParseIP(trimmed); ip != nil {
		return []net.IPAddr{{IP: ip}}, nil
	}

	type queryResult struct {
		ips []net.IP
		err error
	}

	queryCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	ch := make(chan queryResult, 2)
	for _, qtype := range []uint16{dnsTypeA, dnsTypeAAAA} {
		go func(qt uint16) {
			ips, err := r.queryType(queryCtx, trimmed, qt)
			ch <- queryResult{ips: ips, err: err}
		}(qtype)
	}

	var out []net.IPAddr
	var firstErr error
	for range 2 {
		res := <-ch
		if res.err != nil {
			if firstErr == nil {
				firstErr = res.err
			}
			continue
		}
		for _, ip := range res.ips {
			out = append(out, net.IPAddr{IP: ip})
		}
	}

	if len(out) == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return out, nil
}

func (r *DoHResolver) queryType(ctx context.Context, host string, qtype uint16) ([]net.IP, error) {
	wireQuery, err := encodeDNSQuery(host, qtype)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(wireQuery))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("Accept", "application/dns-message")

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("doh %s returned HTTP %d", r.endpoint, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}
	return parseDNSResponse(body, qtype)
}

func encodeDNSQuery(host string, qtype uint16) ([]byte, error) {
	trimmed := strings.TrimSuffix(strings.TrimSpace(host), ".")
	if trimmed == "" || len(trimmed) > 253 {
		return nil, fmt.Errorf("invalid dns host %q", host)
	}

	var idBuf [2]byte
	if _, err := rand.Read(idBuf[:]); err != nil {
		return nil, err
	}

	// 12-byte header + qname + 4-byte qtype/qclass.
	buf := make([]byte, 0, 12+len(trimmed)+2+4)
	buf = append(buf, idBuf[0], idBuf[1])
	buf = append(buf, 0x01, 0x00) // RD=1
	buf = append(buf, 0x00, 0x01) // QDCOUNT=1
	buf = append(buf, 0x00, 0x00) // ANCOUNT=0
	buf = append(buf, 0x00, 0x00) // NSCOUNT=0
	buf = append(buf, 0x00, 0x00) // ARCOUNT=0

	for _, label := range strings.Split(trimmed, ".") {
		if len(label) == 0 || len(label) > 63 {
			return nil, fmt.Errorf("invalid dns label in %q", host)
		}
		buf = append(buf, byte(len(label)))
		buf = append(buf, label...)
	}
	buf = append(buf, 0x00)
	buf = binary.BigEndian.AppendUint16(buf, qtype)
	buf = binary.BigEndian.AppendUint16(buf, 1) // QCLASS IN
	return buf, nil
}

func parseDNSResponse(msg []byte, wantType uint16) ([]net.IP, error) {
	if len(msg) < 12 {
		return nil, errors.New("truncated dns response header")
	}
	flags := binary.BigEndian.Uint16(msg[2:4])
	rcode := flags & 0x000F
	if rcode != 0 {
		if rcode == 3 {
			return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
		}
		return nil, fmt.Errorf("dns error rcode %d", rcode)
	}

	qdCount := int(binary.BigEndian.Uint16(msg[4:6]))
	anCount := int(binary.BigEndian.Uint16(msg[6:8]))

	off := 12
	var err error
	for range qdCount {
		off, err = skipDNSName(msg, off)
		if err != nil {
			return nil, err
		}
		if off+4 > len(msg) {
			return nil, errors.New("truncated dns question")
		}
		off += 4
	}

	var ips []net.IP
	for range anCount {
		off, err = skipDNSName(msg, off)
		if err != nil {
			return nil, err
		}
		if off+10 > len(msg) {
			return nil, errors.New("truncated dns answer header")
		}
		rrType := binary.BigEndian.Uint16(msg[off : off+2])
		rrClass := binary.BigEndian.Uint16(msg[off+2 : off+4])
		rdLen := int(binary.BigEndian.Uint16(msg[off+8 : off+10]))
		off += 10
		if off+rdLen > len(msg) {
			return nil, errors.New("truncated dns rdata")
		}
		rdata := msg[off : off+rdLen]
		off += rdLen

		if rrClass != 1 || rrType != wantType {
			continue
		}
		switch wantType {
		case dnsTypeA:
			if len(rdata) == net.IPv4len {
				ip := make(net.IP, net.IPv4len)
				copy(ip, rdata)
				ips = append(ips, ip)
			}
		case dnsTypeAAAA:
			if len(rdata) == net.IPv6len {
				ip := make(net.IP, net.IPv6len)
				copy(ip, rdata)
				ips = append(ips, ip)
			}
		}
	}
	return ips, nil
}

func skipDNSName(msg []byte, off int) (int, error) {
	for steps := 0; steps < len(msg); steps++ {
		if off >= len(msg) {
			return 0, errors.New("truncated dns name")
		}
		length := int(msg[off])
		if length == 0 {
			return off + 1, nil
		}
		if length&0xC0 == 0xC0 {
			if off+1 >= len(msg) {
				return 0, errors.New("truncated dns name pointer")
			}
			return off + 2, nil
		}
		if length&0xC0 != 0 {
			return 0, errors.New("invalid dns label bits")
		}
		off += 1 + length
		if off > len(msg) {
			return 0, errors.New("dns label exceeds message bounds")
		}
	}
	return 0, errors.New("dns name exceeded bounds")
}

// interleaveIPAddrs alternates IPv6 and IPv4 addresses while preserving order within each family.
func interleaveIPAddrs(ips []net.IPAddr) []net.IPAddr {
	if len(ips) <= 1 {
		return ips
	}
	var v6, v4 []net.IPAddr
	for _, addr := range ips {
		if addr.IP.To4() != nil {
			v4 = append(v4, addr)
		} else {
			v6 = append(v6, addr)
		}
	}
	out := make([]net.IPAddr, 0, len(ips))
	for i := 0; i < len(v6) || i < len(v4); i++ {
		if i < len(v6) {
			out = append(out, v6[i])
		}
		if i < len(v4) {
			out = append(out, v4[i])
		}
	}
	return out
}

func dialHappyEyeballs(ctx context.Context, dialer *net.Dialer, network, port string, ips []net.IPAddr, stagger time.Duration) (net.Conn, error) {
	if len(ips) == 0 {
		return nil, errors.New("no resolved addresses available")
	}
	if len(ips) == 1 {
		return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
	}
	if stagger <= 0 {
		stagger = happyEyeballsStagger
	}

	attemptCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	type dialResult struct {
		conn net.Conn
		err  error
	}
	results := make(chan dialResult, len(ips))

	var mu sync.Mutex
	won := false

	launch := func(addr net.IPAddr) {
		go func() {
			conn, err := dialer.DialContext(attemptCtx, network, net.JoinHostPort(addr.IP.String(), port))
			if err == nil && conn != nil {
				mu.Lock()
				if won {
					mu.Unlock()
					_ = conn.Close()
					results <- dialResult{err: context.Canceled}
					return
				}
				won = true
				mu.Unlock()
				cancel()
				results <- dialResult{conn: conn}
				return
			}
			results <- dialResult{err: err}
		}()
	}

	launch(ips[0])
	nextIdx := 1
	inflight := 1

	timer := time.NewTimer(stagger)
	defer timer.Stop()

	var lastErr error
	for inflight > 0 {
		var timerCh <-chan time.Time
		if nextIdx < len(ips) {
			timerCh = timer.C
		}
		select {
		case res := <-results:
			inflight--
			if res.conn != nil {
				return res.conn, nil
			}
			if res.err != nil {
				lastErr = res.err
			}
			if nextIdx < len(ips) {
				launch(ips[nextIdx])
				nextIdx++
				inflight++
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				if nextIdx < len(ips) {
					timer.Reset(stagger)
				}
			}
		case <-timerCh:
			if nextIdx < len(ips) {
				launch(ips[nextIdx])
				nextIdx++
				inflight++
				if nextIdx < len(ips) {
					timer.Reset(stagger)
				}
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	if lastErr == nil {
		lastErr = errors.New("all dial attempts failed")
	}
	return nil, lastErr
}
