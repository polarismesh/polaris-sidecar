package recursor

import (
	"net"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/polarismesh/polaris-sidecar/internal/resolver/common"
)

type captureResponseWriter struct {
	addr net.Addr
	msg  *dns.Msg
}

func (w *captureResponseWriter) WriteMsg(m *dns.Msg) error {
	w.msg = m
	return nil
}

func (w *captureResponseWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *captureResponseWriter) Close() error                { return nil }
func (w *captureResponseWriter) LocalAddr() net.Addr         { return w.addr }
func (w *captureResponseWriter) RemoteAddr() net.Addr        { return w.addr }
func (w *captureResponseWriter) TsigStatus() error           { return nil }
func (w *captureResponseWriter) TsigTimersOnly(bool)         {}
func (w *captureResponseWriter) Hijack()                     {}

func startUpstream(t *testing.T, handler dns.HandlerFunc) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fail to listen upstream: %v", err)
	}
	server := &dns.Server{PacketConn: pc, Handler: handler}
	go func() {
		_ = server.ActivateAndServe()
	}()
	t.Cleanup(func() {
		_ = server.Shutdown()
	})
	return pc.LocalAddr().String()
}

func answerHandler(address string) dns.HandlerFunc {
	return func(w dns.ResponseWriter, r *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetReply(r)
		resp.Answer = append(resp.Answer, &dns.A{
			Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
			A:   net.ParseIP(address),
		})
		_ = w.WriteMsg(resp)
	}
}

func badCookieHandler() dns.HandlerFunc {
	return func(w dns.ResponseWriter, r *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetReply(r)
		resp.Rcode = dns.RcodeBadCookie
		cookie := new(dns.EDNS0_COOKIE)
		cookie.Code = dns.EDNS0COOKIE
		cookie.Cookie = "0102030405060708"
		edns := new(dns.OPT)
		edns.Hdr.Name = "."
		edns.Hdr.Rrtype = dns.TypeOPT
		edns.Option = append(edns.Option, cookie)
		resp.Extra = append(resp.Extra, edns)
		_ = w.WriteMsg(resp)
	}
}

func newQuery(name string) *dns.Msg {
	req := new(dns.Msg)
	req.SetQuestion(name, dns.TypeA)
	return req
}

func newUDPWriter() *captureResponseWriter {
	return &captureResponseWriter{addr: &net.UDPAddr{IP: net.ParseIP("10.0.0.2"), Port: 12345}}
}

func TestHandleDNSForwardsOriginalQuestion(t *testing.T) {
	received := make(chan string, 1)
	upstream := startUpstream(t, func(w dns.ResponseWriter, r *dns.Msg) {
		received <- r.Question[0].Name
		answerHandler("110.242.68.3")(w, r)
	})
	proxy := BuildProxy(&Config{
		// 现场配置：三条搜索域，客户端已经把绝对域名发过来了
		Search:   []string{"tjdapp-prod.svc.cluster.local.", "svc.cluster.local.", "cluster.local."},
		Timeout:  1,
		Attempts: 2,
		Upstream: []string{upstream},
	})

	resp := proxy.HandleDNS("udp", newUDPWriter(), newQuery("baidu.com."))
	if resp == nil {
		t.Fatal("expect a response, got nil")
	}
	if got := <-received; got != "baidu.com." {
		t.Errorf("upstream question = %q, want %q", got, "baidu.com.")
	}
	if len(resp.Question) != 1 || resp.Question[0].Name != "baidu.com." {
		t.Errorf("response question = %v, want baidu.com.", resp.Question)
	}
	if resp.Rcode != dns.RcodeSuccess {
		t.Errorf("response rcode = %s, want NOERROR", dns.RcodeToString[resp.Rcode])
	}
}

func TestHandleDNSOverTCP(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fail to listen upstream: %v", err)
	}
	server := &dns.Server{Listener: listener, Net: "tcp", Handler: answerHandler("110.242.68.3")}
	go func() {
		_ = server.ActivateAndServe()
	}()
	t.Cleanup(func() {
		_ = server.Shutdown()
	})
	proxy := BuildProxy(&Config{Timeout: 1, Attempts: 1, Upstream: []string{listener.Addr().String()}})
	writer := &captureResponseWriter{addr: &net.TCPAddr{IP: net.ParseIP("10.0.0.2"), Port: 12345}}

	resp := proxy.HandleDNS("tcp", writer, newQuery("baidu.com."))
	if resp == nil {
		t.Fatal("expect a response, got nil")
	}
	if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Errorf("unexpected response: %s", resp)
	}
}

func TestHandleDNSReturnsNXDOMAIN(t *testing.T) {
	upstream := startUpstream(t, func(w dns.ResponseWriter, r *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetRcode(r, dns.RcodeNameError)
		resp.Ns = append(resp.Ns, &dns.SOA{
			Hdr:     dns.RR_Header{Name: "example.", Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 60},
			Ns:      "ns1.example.",
			Mbox:    "hostmaster.example.",
			Serial:  1,
			Refresh: 3600,
			Retry:   900,
			Expire:  604800,
			Minttl:  60,
		})
		_ = w.WriteMsg(resp)
	})
	proxy := BuildProxy(&Config{Timeout: 1, Attempts: 2, Upstream: []string{upstream}})

	resp := proxy.HandleDNS("udp", newUDPWriter(), newQuery("not-exist.example."))
	if resp == nil {
		t.Fatal("expect a response, got nil")
	}
	if resp.Rcode != dns.RcodeNameError {
		t.Errorf("response rcode = %s, want NXDOMAIN", dns.RcodeToString[resp.Rcode])
	}
	if len(resp.Answer) != 0 || len(resp.Ns) != 1 {
		t.Errorf("response sections changed, answer: %d, ns: %d", len(resp.Answer), len(resp.Ns))
	}
}

func TestHandleDNSFallsBackWhenUpstreamTimesOut(t *testing.T) {
	release := make(chan struct{})
	slow := startUpstream(t, func(w dns.ResponseWriter, r *dns.Msg) {
		<-release
	})
	fast := startUpstream(t, answerHandler("110.242.68.3"))
	proxy := BuildProxy(&Config{Timeout: 1, Attempts: 2, Upstream: []string{slow, fast}})
	t.Cleanup(func() { close(release) })

	start := time.Now()
	resp := proxy.HandleDNS("udp", newUDPWriter(), newQuery("www.baidu.com."))
	if resp == nil {
		t.Fatal("expect the second upstream to answer, got nil")
	}
	if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Errorf("unexpected response from backup upstream: %s", resp)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("fallback took too long: %s", elapsed)
	}
}

func TestHandleDNSFallsBackOnRetryableRcode(t *testing.T) {
	failing := startUpstream(t, func(w dns.ResponseWriter, r *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetRcode(r, dns.RcodeServerFailure)
		_ = w.WriteMsg(resp)
	})
	working := startUpstream(t, answerHandler("110.242.68.3"))
	proxy := BuildProxy(&Config{Timeout: 1, Attempts: 2, Upstream: []string{failing, working}})

	resp := proxy.HandleDNS("udp", newUDPWriter(), newQuery("www.baidu.com."))
	if resp == nil {
		t.Fatal("expect the second upstream to answer, got nil")
	}
	if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Errorf("unexpected response from backup upstream: %s", resp)
	}
}

func TestHandleDNSWithoutUpstream(t *testing.T) {
	proxy := BuildProxy(&Config{Timeout: 1, Attempts: 2})

	if resp := proxy.HandleDNS("udp", newUDPWriter(), newQuery("baidu.com.")); resp != nil {
		t.Errorf("expect nil response without upstream, got %s", resp)
	}
}

func TestHandleDNSRejectsMismatchedResponse(t *testing.T) {
	upstream := startUpstream(t, func(w dns.ResponseWriter, r *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetReply(r)
		resp.Question[0].Name = "other.example."
		_ = w.WriteMsg(resp)
	})
	proxy := BuildProxy(&Config{Timeout: 1, Attempts: 2, Upstream: []string{upstream}})

	if resp := proxy.HandleDNS("udp", newUDPWriter(), newQuery("baidu.com.")); resp != nil {
		t.Errorf("expect nil for mismatched upstream response, got %s", resp)
	}
}

func TestHandleDNSKeepsTruncatedResponse(t *testing.T) {
	upstream := startUpstream(t, func(w dns.ResponseWriter, r *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetReply(r)
		resp.Truncated = true
		_ = w.WriteMsg(resp)
	})
	proxy := BuildProxy(&Config{Timeout: 1, Attempts: 2, Upstream: []string{upstream}})

	resp := proxy.HandleDNS("udp", newUDPWriter(), newQuery("baidu.com."))
	if resp == nil {
		t.Fatal("expect a response, got nil")
	}
	if !resp.Truncated {
		t.Error("expect the TC bit to be kept for client TCP retry")
	}
}

func TestHandleDNSRetriesTruncatedServFail(t *testing.T) {
	failing := startUpstream(t, func(w dns.ResponseWriter, r *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetRcode(r, dns.RcodeServerFailure)
		resp.Truncated = true
		_ = w.WriteMsg(resp)
	})
	working := startUpstream(t, answerHandler("110.242.68.3"))
	proxy := BuildProxy(&Config{Timeout: 1, Attempts: 2, Upstream: []string{failing, working}})

	resp := proxy.HandleDNS("udp", newUDPWriter(), newQuery("baidu.com."))
	if resp == nil {
		t.Fatal("expect the second upstream to answer, got nil")
	}
	if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Errorf("unexpected response from backup upstream: %s", resp)
	}
	if resp.Truncated {
		t.Error("expect the successful backup response to clear TC")
	}
}

func TestHandleDNSReturnsBadCookie(t *testing.T) {
	upstream := startUpstream(t, badCookieHandler())
	proxy := BuildProxy(&Config{Timeout: 1, Attempts: 2, Upstream: []string{upstream}})

	req := newQuery("baidu.com.")
	req.SetEdns0(1232, false)
	resp := proxy.HandleDNS("udp", newUDPWriter(), req)
	if resp == nil {
		t.Fatal("expect BADCOOKIE to be returned to the client, got nil")
	}
	if resp.Rcode != dns.RcodeBadCookie {
		t.Errorf("response rcode = %d, want BADCOOKIE", resp.Rcode)
	}
	if resp.IsEdns0() == nil {
		t.Error("expect the EDNS client to receive the upstream OPT")
	}
}

func TestHandleDNSNonEDNSBadCookieFallsBack(t *testing.T) {
	bad := startUpstream(t, badCookieHandler())
	working := startUpstream(t, answerHandler("110.242.68.3"))
	proxy := BuildProxy(&Config{Timeout: 1, Attempts: 2, Upstream: []string{bad, working}})

	resp := proxy.HandleDNS("udp", newUDPWriter(), newQuery("baidu.com."))
	if resp == nil {
		t.Fatal("expect the second upstream to answer, got nil")
	}
	if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Errorf("unexpected response from backup upstream: %s", resp)
	}
}

func TestHandleDNSReadsLargeUpstreamResponseBeforeTruncation(t *testing.T) {
	upstreamSize := make(chan uint16, 1)
	upstream := startUpstream(t, func(w dns.ResponseWriter, r *dns.Msg) {
		size := uint16(0)
		if opt := r.IsEdns0(); opt != nil {
			size = opt.UDPSize()
		}
		upstreamSize <- size
		resp := new(dns.Msg)
		resp.SetReply(r)
		for i := 0; i < 100; i++ {
			resp.Answer = append(resp.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.ParseIP("110.242.68.3"),
			})
		}
		_ = w.WriteMsg(resp)
	})
	proxy := BuildProxy(&Config{Timeout: 1, Attempts: 1, Upstream: []string{upstream}})

	req := newQuery("large.example.")
	req.SetEdns0(512, false)
	resp := proxy.HandleDNS("udp", newUDPWriter(), req)
	if got := <-upstreamSize; got != 512 {
		t.Errorf("upstream request EDNS size = %d, want the client's 512", got)
	}
	if resp == nil {
		t.Fatal("expect the large upstream response, got nil")
	}
	if len(resp.Answer) != 100 {
		t.Fatalf("answer records = %d, want 100 before downstream truncation", len(resp.Answer))
	}

	writer := newUDPWriter()
	common.WriteDnsUpstreamResponse("udp", writer, req, resp)
	if writer.msg == nil {
		t.Fatal("expect a downstream response, got nil")
	}
	if !writer.msg.Truncated {
		t.Error("expect TC when the large response is truncated to the client's EDNS size")
	}
	packed, err := writer.msg.Pack()
	if err != nil {
		t.Fatalf("fail to pack downstream response: %v", err)
	}
	if len(packed) > 512 {
		t.Errorf("downstream response size = %d, want at most 512 bytes", len(packed))
	}
}

func TestRotatingUpstreamNext(t *testing.T) {
	upstream := &RotatingUpstream{servers: []string{"a:53", "b:53", "c:53"}}
	for _, want := range [][]string{
		{"a:53", "b:53", "c:53"},
		{"b:53", "c:53", "a:53"},
		{"c:53", "a:53", "b:53"},
	} {
		got := upstream.Next()
		if len(got) != len(want) {
			t.Fatalf("upstream order = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("upstream order = %v, want %v", got, want)
				break
			}
		}
	}

	empty := &RotatingUpstream{}
	if got := empty.Next(); got != nil {
		t.Errorf("expect nil for empty upstream list, got %v", got)
	}
}
