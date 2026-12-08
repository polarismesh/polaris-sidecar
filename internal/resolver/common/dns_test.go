package common

import (
	"net"
	"testing"

	"github.com/miekg/dns"
)

type testResponseWriter struct {
	addr net.Addr
	msg  *dns.Msg
}

func (w *testResponseWriter) WriteMsg(m *dns.Msg) error {
	w.msg = m
	return nil
}

func (w *testResponseWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *testResponseWriter) Close() error                { return nil }
func (w *testResponseWriter) LocalAddr() net.Addr         { return w.addr }
func (w *testResponseWriter) RemoteAddr() net.Addr        { return w.addr }
func (w *testResponseWriter) TsigStatus() error           { return nil }
func (w *testResponseWriter) TsigTimersOnly(bool)         {}
func (w *testResponseWriter) Hijack()                     {}

func newUDPWriter() *testResponseWriter {
	return &testResponseWriter{addr: &net.UDPAddr{IP: net.ParseIP("10.0.0.2"), Port: 12345}}
}

func newEDNSMessage(udpSize uint16, cookie string) *dns.Msg {
	edns := new(dns.OPT)
	edns.Hdr.Name = "."
	edns.Hdr.Rrtype = dns.TypeOPT
	edns.SetUDPSize(udpSize)
	if cookie != "" {
		edns.Option = append(edns.Option, &dns.EDNS0_COOKIE{Code: dns.EDNS0COOKIE, Cookie: cookie})
	}
	msg := new(dns.Msg)
	msg.Extra = append(msg.Extra, edns)
	return msg
}

func TestWriteDnsUpstreamResponseKeepsRcodeAndSingleOPT(t *testing.T) {
	req := new(dns.Msg)
	req.SetQuestion("not-exist.example.", dns.TypeA)
	req.SetEdns0(1232, false)

	upstream := new(dns.Msg)
	upstream.SetReply(req)
	upstream.Rcode = dns.RcodeNameError
	upstream.RecursionAvailable = true
	upstream.Ns = append(upstream.Ns, &dns.SOA{
		Hdr:     dns.RR_Header{Name: "example.", Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 60},
		Ns:      "ns1.example.",
		Mbox:    "hostmaster.example.",
		Serial:  1,
		Refresh: 3600,
		Retry:   900,
		Expire:  604800,
		Minttl:  60,
	})
	// 上游已经带了 OPT，回包不能再追加一条
	ednsMessage := newEDNSMessage(1232, "0102030405060708")
	upstream.Extra = append(upstream.Extra, ednsMessage.Extra...)

	writer := newUDPWriter()
	WriteDnsUpstreamResponse("udp", writer, req, upstream)

	msg := writer.msg
	if msg == nil {
		t.Fatal("expect a written response, got nil")
	}
	if msg.Rcode != dns.RcodeNameError {
		t.Errorf("rcode = %s, want NXDOMAIN", dns.RcodeToString[msg.Rcode])
	}
	if len(msg.Extra) != 1 {
		t.Fatalf("extra records = %d, want exactly one OPT", len(msg.Extra))
	}
	opt, ok := msg.Extra[0].(*dns.OPT)
	if !ok {
		t.Fatalf("extra record = %T, want *dns.OPT", msg.Extra[0])
	}
	if len(opt.Option) != 1 {
		t.Errorf("edns options = %d, want the upstream COOKIE to be kept", len(opt.Option))
	}
	if !msg.RecursionAvailable {
		t.Error("expect the upstream RA bit to be kept")
	}
	if msg.Authoritative {
		t.Error("expect the upstream AA bit to be kept")
	}
	if len(msg.Ns) != 1 {
		t.Errorf("authority records = %d, want the upstream SOA to be kept", len(msg.Ns))
	}
	if msg.Id != req.Id {
		t.Errorf("response id = %d, want %d", msg.Id, req.Id)
	}
}

func TestWriteDnsUpstreamResponseDropsOPTForNonEDNSRequest(t *testing.T) {
	req := new(dns.Msg)
	req.SetQuestion("baidu.com.", dns.TypeA)

	upstream := new(dns.Msg)
	upstream.SetReply(req)
	upstream.Extra = append(upstream.Extra, newEDNSMessage(1232, "").Extra...)

	writer := newUDPWriter()
	WriteDnsUpstreamResponse("udp", writer, req, upstream)

	if len(writer.msg.Extra) != 0 {
		t.Errorf("extra records = %d, want no OPT for a non-EDNS client", len(writer.msg.Extra))
	}
}

func TestWriteDnsUpstreamResponseAddsOPTWhenUpstreamHasNone(t *testing.T) {
	req := new(dns.Msg)
	req.SetQuestion("baidu.com.", dns.TypeA)
	req.SetEdns0(1232, false)

	upstream := new(dns.Msg)
	upstream.SetReply(req)
	upstream.Answer = append(upstream.Answer, &dns.A{
		Hdr: dns.RR_Header{Name: "baidu.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
		A:   net.ParseIP("110.242.68.3"),
	})

	writer := newUDPWriter()
	WriteDnsUpstreamResponse("udp", writer, req, upstream)

	if len(writer.msg.Extra) != 1 {
		t.Fatalf("extra records = %d, want one OPT", len(writer.msg.Extra))
	}
	opt, ok := writer.msg.Extra[0].(*dns.OPT)
	if !ok {
		t.Fatalf("extra record = %T, want *dns.OPT", writer.msg.Extra[0])
	}
	if opt.UDPSize() != 1232 {
		t.Errorf("edns udp size = %d, want 1232", opt.UDPSize())
	}
	if len(writer.msg.Answer) != 1 {
		t.Errorf("answer records = %d, want 1", len(writer.msg.Answer))
	}
}

func TestWriteDnsUpstreamResponseTruncatesToRequestSize(t *testing.T) {
	req := new(dns.Msg)
	req.SetQuestion("baidu.com.", dns.TypeA)
	req.SetEdns0(512, false)

	upstream := new(dns.Msg)
	upstream.SetReply(req)
	for i := 0; i < 60; i++ {
		upstream.Answer = append(upstream.Answer, &dns.A{
			Hdr: dns.RR_Header{Name: "baidu.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
			A:   net.ParseIP("110.242.68.3"),
		})
	}

	writer := newUDPWriter()
	WriteDnsUpstreamResponse("udp", writer, req, upstream)

	if !writer.msg.Truncated {
		t.Error("expect TC to be set when the answer does not fit the client's buffer")
	}
	packed, err := writer.msg.Pack()
	if err != nil {
		t.Fatalf("fail to pack response: %v", err)
	}
	if len(packed) > 512 {
		t.Errorf("response size = %d, want at most 512 bytes", len(packed))
	}
	if len(writer.msg.Extra) != 1 {
		t.Errorf("extra records = %d, want the single OPT to survive truncation", len(writer.msg.Extra))
	}
}

func TestWriteDnsUpstreamResponseDropsPaddingToFitClientSize(t *testing.T) {
	req := new(dns.Msg)
	req.SetQuestion("baidu.com.", dns.TypeA)
	req.SetEdns0(512, false)

	upstream := new(dns.Msg)
	upstream.SetReply(req)
	upstream.Rcode = dns.RcodeBadCookie
	upstream.Answer = append(upstream.Answer, &dns.A{
		Hdr: dns.RR_Header{Name: "baidu.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
		A:   net.ParseIP("110.242.68.3"),
	})
	edns := new(dns.OPT)
	edns.Hdr.Name = "."
	edns.Hdr.Rrtype = dns.TypeOPT
	edns.SetUDPSize(1232)
	edns.Option = append(edns.Option, &dns.EDNS0_PADDING{Padding: make([]byte, 600)})
	upstream.Extra = append(upstream.Extra, edns)

	writer := newUDPWriter()
	WriteDnsUpstreamResponse("udp", writer, req, upstream)

	msg := writer.msg
	if msg.Rcode != dns.RcodeBadCookie {
		t.Errorf("rcode = %s, want BADCOOKIE", dns.RcodeToString[msg.Rcode])
	}
	if !msg.Truncated {
		t.Error("expect TC when the oversized padding is removed")
	}
	if len(msg.Answer) != 0 {
		t.Errorf("answer records = %d, want 0 after truncation", len(msg.Answer))
	}
	if len(msg.Extra) != 1 {
		t.Fatalf("extra records = %d, want exactly one OPT", len(msg.Extra))
	}
	opt, ok := msg.Extra[0].(*dns.OPT)
	if !ok {
		t.Fatalf("extra record = %T, want *dns.OPT", msg.Extra[0])
	}
	for _, option := range opt.Option {
		if _, isPadding := option.(*dns.EDNS0_PADDING); isPadding {
			t.Error("expect padding to be removed when it exceeds the client's buffer")
		}
	}
	packed, err := msg.Pack()
	if err != nil {
		t.Fatalf("fail to pack response: %v", err)
	}
	if len(packed) > 512 {
		t.Errorf("response size = %d, want at most 512 bytes", len(packed))
	}
}

func TestWriteDnsUpstreamResponseFallsBackToMinimalOPT(t *testing.T) {
	req := new(dns.Msg)
	req.SetQuestion("baidu.com.", dns.TypeA)
	req.SetEdns0(512, false)

	upstream := new(dns.Msg)
	upstream.SetReply(req)
	upstream.Rcode = dns.RcodeBadCookie
	upstream.Answer = append(upstream.Answer, &dns.A{
		Hdr: dns.RR_Header{Name: "baidu.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
		A:   net.ParseIP("110.242.68.3"),
	})
	edns := new(dns.OPT)
	edns.Hdr.Name = "."
	edns.Hdr.Rrtype = dns.TypeOPT
	edns.SetUDPSize(1232)
	edns.Option = append(edns.Option, &dns.EDNS0_LOCAL{Code: dns.EDNS0LOCALSTART, Data: make([]byte, 600)})
	upstream.Extra = append(upstream.Extra, edns)

	writer := newUDPWriter()
	WriteDnsUpstreamResponse("udp", writer, req, upstream)

	msg := writer.msg
	if msg.Rcode != dns.RcodeBadCookie {
		t.Errorf("rcode = %s, want BADCOOKIE", dns.RcodeToString[msg.Rcode])
	}
	if !msg.Truncated {
		t.Error("expect TC when the response falls back to a minimal OPT")
	}
	if len(msg.Answer) != 0 {
		t.Errorf("answer records = %d, want 0 after truncation", len(msg.Answer))
	}
	if len(msg.Extra) != 1 {
		t.Fatalf("extra records = %d, want exactly one OPT", len(msg.Extra))
	}
	opt, ok := msg.Extra[0].(*dns.OPT)
	if !ok {
		t.Fatalf("extra record = %T, want *dns.OPT", msg.Extra[0])
	}
	if len(opt.Option) != 0 {
		t.Errorf("edns options = %d, want a minimal OPT", len(opt.Option))
	}
	if opt.UDPSize() != 512 {
		t.Errorf("edns udp size = %d, want the client's 512", opt.UDPSize())
	}
	packed, err := msg.Pack()
	if err != nil {
		t.Fatalf("fail to pack response: %v", err)
	}
	if len(packed) > 512 {
		t.Errorf("response size = %d, want at most 512 bytes", len(packed))
	}
}

func TestWriteDnsResponseKeepsLocalRcode(t *testing.T) {
	req := new(dns.Msg)
	req.SetQuestion("not-exist.example.", dns.TypeA)

	local := new(dns.Msg)
	local.Rcode = dns.RcodeNameError

	writer := newUDPWriter()
	WriteDnsResponse("udp", writer, req, local)

	if writer.msg.Rcode != dns.RcodeNameError {
		t.Errorf("rcode = %s, want NXDOMAIN", dns.RcodeToString[writer.msg.Rcode])
	}
	if !writer.msg.Authoritative {
		t.Error("expect the local answer to be authoritative")
	}
}
