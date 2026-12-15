package pinterest

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func buildTestDNSResponse(req []byte, rcode uint16, answers []testDNSAnswer) []byte {
	resp := make([]byte, 0, 128)
	resp = append(resp, req[0], req[1])
	flags := uint16(0x8180) | (rcode & 0x000F)
	resp = binary.BigEndian.AppendUint16(resp, flags)
	resp = binary.BigEndian.AppendUint16(resp, 1) // QDCOUNT
	resp = binary.BigEndian.AppendUint16(resp, uint16(len(answers)))
	resp = binary.BigEndian.AppendUint16(resp, 0)
	resp = binary.BigEndian.AppendUint16(resp, 0)

	// Echo question section from req[12:].
	resp = append(resp, req[12:]...)

	for _, ans := range answers {
		if ans.usePointer {
			resp = append(resp, 0xC0, 0x0C)
		} else {
			for _, label := range strings.Split(ans.name, ".") {
				resp = append(resp, byte(len(label)))
				resp = append(resp, label...)
			}
			resp = append(resp, 0x00)
		}
		resp = binary.BigEndian.AppendUint16(resp, ans.rrType)
		resp = binary.BigEndian.AppendUint16(resp, 1) // IN
		resp = binary.BigEndian.AppendUint32(resp, 60)
		resp = binary.BigEndian.AppendUint16(resp, uint16(len(ans.rdata)))
		resp = append(resp, ans.rdata...)
	}
	return resp
}

type testDNSAnswer struct {
	usePointer bool
	name       string
	rrType     uint16
	rdata      []byte
}

func TestEncodeAndParseDNSMessage(t *testing.T) {
	qA, err := encodeDNSQuery("i.pinimg.com", dnsTypeA)
	if err != nil {
		t.Fatalf("encodeDNSQuery A failed: %v", err)
	}
	if _, err := encodeDNSQuery("", dnsTypeA); err == nil {
		t.Fatal("expected error for empty hostname")
	}
	if _, err := encodeDNSQuery(strings.Repeat("a", 64)+".com", dnsTypeA); err == nil {
		t.Fatal("expected error for overlong label")
	}

	// CNAME record followed by compressed-pointer A record.
	cnameData := []byte{3, 'c', 'd', 'n', 0xC0, 0x0E}
	respA := buildTestDNSResponse(qA, 0, []testDNSAnswer{
		{usePointer: true, rrType: 5, rdata: cnameData},
		{usePointer: true, rrType: dnsTypeA, rdata: net.ParseIP("151.101.64.84").To4()},
	})
	ips, err := parseDNSResponse(respA, dnsTypeA)
	if err != nil {
		t.Fatalf("parseDNSResponse A failed: %v", err)
	}
	if len(ips) != 1 || ips[0].String() != "151.101.64.84" {
		t.Fatalf("unexpected A IPs: %+v", ips)
	}

	qAAAA, err := encodeDNSQuery("i.pinimg.com", dnsTypeAAAA)
	if err != nil {
		t.Fatalf("encodeDNSQuery AAAA failed: %v", err)
	}
	respAAAA := buildTestDNSResponse(qAAAA, 0, []testDNSAnswer{
		{usePointer: true, rrType: dnsTypeAAAA, rdata: net.ParseIP("2a04:4e42:200::84").To16()},
	})
	ips6, err := parseDNSResponse(respAAAA, dnsTypeAAAA)
	if err != nil {
		t.Fatalf("parseDNSResponse AAAA failed: %v", err)
	}
	if len(ips6) != 1 || ips6[0].String() != "2a04:4e42:200::84" {
		t.Fatalf("unexpected AAAA IPs: %+v", ips6)
	}

	// NXDOMAIN
	nxResp := buildTestDNSResponse(qA, 3, nil)
	_, err = parseDNSResponse(nxResp, dnsTypeA)
	var dnsErr *net.DNSError
	if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
		t.Fatalf("expected IsNotFound DNSError, got %v", err)
	}

	// SERVFAIL
	if _, err := parseDNSResponse(buildTestDNSResponse(qA, 2, nil), dnsTypeA); err == nil {
		t.Fatal("expected error for rcode 2")
	}

	// Malformed / truncated safety
	for _, bad := range [][]byte{
		{},
		{1, 2, 3},
		respA[:len(respA)-2],
		append(append([]byte{}, respA[:12]...), 0xFF, 0x00),
	} {
		if _, err := parseDNSResponse(bad, dnsTypeA); err == nil {
			t.Fatalf("expected error for truncated/malformed packet len=%d", len(bad))
		}
	}
}

func TestDoHResolverLookupIPAddr(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Content-Type") != "application/dns-message" {
			http.Error(w, "ct", http.StatusUnsupportedMediaType)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) < 12 {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		off, err := skipDNSName(body, 12)
		if err != nil || off+4 > len(body) {
			http.Error(w, "bad q", http.StatusBadRequest)
			return
		}
		qtype := binary.BigEndian.Uint16(body[off : off+2])

		var answers []testDNSAnswer
		switch qtype {
		case dnsTypeA:
			answers = []testDNSAnswer{{usePointer: true, rrType: dnsTypeA, rdata: net.ParseIP("104.97.14.51").To4()}}
		case dnsTypeAAAA:
			answers = []testDNSAnswer{{usePointer: true, rrType: dnsTypeAAAA, rdata: net.ParseIP("2a04:4e42:200::84").To16()}}
		}
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(buildTestDNSResponse(body, 0, answers))
	}))
	defer srv.Close()

	res := &DoHResolver{
		endpoint: srv.URL,
		timeout:  2 * time.Second,
		client:   srv.Client(),
	}

	// Literal IP skips network.
	lit, err := res.LookupIPAddr(context.Background(), "1.1.1.1")
	if err != nil || len(lit) != 1 || lit[0].IP.String() != "1.1.1.1" {
		t.Fatalf("unexpected literal IP lookup: %+v err=%v", lit, err)
	}

	addrs, err := res.LookupIPAddr(context.Background(), "i.pinimg.com")
	if err != nil {
		t.Fatalf("LookupIPAddr failed: %v", err)
	}
	if len(addrs) != 2 {
		t.Fatalf("expected 2 addresses (A + AAAA), got %+v", addrs)
	}

	// Server returning HTTP 500 causes error.
	errSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer errSrv.Close()
	errRes := &DoHResolver{endpoint: errSrv.URL, timeout: time.Second, client: errSrv.Client()}
	if _, err := errRes.LookupIPAddr(context.Background(), "i.pinimg.com"); err == nil {
		t.Fatal("expected error on HTTP 500 from DoH endpoint")
	}
}

func TestNewResolverValidation(t *testing.T) {
	if r, err := NewResolver("   ", 5*time.Second); err != nil || r != nil {
		t.Fatalf("expected nil resolver for empty spec, got %v err=%v", r, err)
	}

	r, err := NewResolver("https://1.1.1.1/dns-query", 5*time.Second)
	if err != nil {
		t.Fatalf("expected DoH resolver, got err=%v", err)
	}
	if _, ok := r.(*DoHResolver); !ok {
		t.Fatalf("expected *DoHResolver, got %T", r)
	}

	for _, valid := range []string{
		"1.1.1.1",
		"1.1.1.1:5353",
		"2606:4700:4700::1111",
		"[2606:4700:4700::1111]:5353",
		"udp://8.8.8.8",
		"tcp://9.9.9.9:53",
	} {
		nr, err := NewResolver(valid, 3*time.Second)
		if err != nil {
			t.Fatalf("NewResolver(%q) failed: %v", valid, err)
		}
		if _, ok := nr.(*net.Resolver); !ok {
			t.Fatalf("NewResolver(%q) expected *net.Resolver, got %T", valid, nr)
		}
	}

	for _, invalid := range []string{
		"http://1.1.1.1/dns-query",
		"https:///dns-query",
		"ftp://1.1.1.1",
		"1.1.1.1:99999",
		"1.1.1.1:abc",
	} {
		if _, err := NewResolver(invalid, 3*time.Second); err == nil {
			t.Fatalf("NewResolver(%q) expected validation error", invalid)
		}
	}
}

func TestInterleaveIPAddrs(t *testing.T) {
	in := []net.IPAddr{
		{IP: net.ParseIP("1.1.1.1")},
		{IP: net.ParseIP("1.0.0.1")},
		{IP: net.ParseIP("2606:4700:4700::1111")},
		{IP: net.ParseIP("2606:4700:4700::1001")},
	}
	got := interleaveIPAddrs(in)
	want := []string{
		"2606:4700:4700::1111",
		"1.1.1.1",
		"2606:4700:4700::1001",
		"1.0.0.1",
	}
	if len(got) != len(want) {
		t.Fatalf("len=%d want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].IP.String() != want[i] {
			t.Fatalf("idx %d got %s want %s", i, got[i].IP.String(), want[i])
		}
	}
}

func TestDialHappyEyeballs(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	defer ln.Close()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	_, port, _ := net.SplitHostPort(ln.Addr().String())
	dialer := &net.Dialer{Timeout: 2 * time.Second}

	// First candidate is non-routable / TEST-NET (likely blackhole) or closed, second is live loopback.
	// Using 192.0.2.1 (TEST-NET-1) first tests stagger fallback to 127.0.0.1.
	ips := []net.IPAddr{
		{IP: net.ParseIP("192.0.2.1")},
		{IP: net.ParseIP("127.0.0.1")},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	t0 := time.Now()
	conn, err := dialHappyEyeballs(ctx, dialer, "tcp", port, ips, 25*time.Millisecond)
	if err != nil {
		t.Fatalf("dialHappyEyeballs failed: %v", err)
	}
	_ = conn.Close()
	if time.Since(t0) > time.Second {
		t.Fatalf("expected fast Happy Eyeballs fallback, took %v", time.Since(t0))
	}
}
