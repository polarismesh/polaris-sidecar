/**
 * Tencent is pleased to support the open source community by making Polaris available.
 *
 * Copyright (C) 2019 THL A29 Limited, a Tencent company. All rights reserved.
 *
 * Licensed under the BSD 3-Clause License (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 * https://opensource.org/licenses/BSD-3-Clause
 *
 * Unless required by applicable law or agreed to in writing, software distributed
 * under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR
 * CONDITIONS OF ANY KIND, either express or implied. See the License for the
 * specific language governing permissions and limitations under the License.
 */

package resolver

import (
	"net"
	"testing"

	"github.com/miekg/dns"

	"github.com/polarismesh/polaris-sidecar/internal/resolver/recursor"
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

func Test_dnsHandler_proxyKeepsClientQuestion(t *testing.T) {
	received := make(chan string, 1)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fail to listen upstream: %v", err)
	}
	upstream := &dns.Server{
		PacketConn: pc,
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
			received <- r.Question[0].Name
			resp := new(dns.Msg)
			resp.SetReply(r)
			resp.Answer = append(resp.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.ParseIP("110.242.68.3"),
			})
			_ = w.WriteMsg(resp)
		}),
	}
	go func() {
		_ = upstream.ActivateAndServe()
	}()
	t.Cleanup(func() {
		_ = upstream.Shutdown()
	})

	handler := buildDnsHandler("udp", nil, recursor.BuildProxy(&recursor.Config{
		// 现场配置：ndots 5 加三条搜索域
		Search:   []string{"tjdapp-prod.svc.cluster.local.", "svc.cluster.local.", "cluster.local."},
		Timeout:  1,
		Attempts: 2,
		Upstream: []string{pc.LocalAddr().String()},
	}))

	req := new(dns.Msg)
	req.SetQuestion("baidu.com.", dns.TypeA)
	req.SetEdns0(1232, false)
	writer := &captureResponseWriter{addr: &net.UDPAddr{IP: net.ParseIP("10.0.0.2"), Port: 12345}}

	handler.ServeDNS(writer, req)

	if got := <-received; got != "baidu.com." {
		t.Errorf("upstream question = %q, want baidu.com.", got)
	}
	msg := writer.msg
	if msg == nil {
		t.Fatal("expect a response, got nil")
	}
	if msg.Rcode != dns.RcodeSuccess {
		t.Errorf("rcode = %s, want NOERROR", dns.RcodeToString[msg.Rcode])
	}
	if len(msg.Question) != 1 || msg.Question[0].Name != "baidu.com." {
		t.Errorf("question = %v, want baidu.com.", msg.Question)
	}
	if len(msg.Answer) != 1 {
		t.Errorf("answer records = %d, want 1", len(msg.Answer))
	}
	if len(msg.Extra) != 1 {
		t.Errorf("extra records = %d, want exactly one OPT", len(msg.Extra))
	}
	if msg.Id != req.Id {
		t.Errorf("response id = %d, want %d", msg.Id, req.Id)
	}
}

func Test_dnsHandler_nonEDNSExtendedRcodeReturnsServFail(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fail to listen upstream: %v", err)
	}
	upstream := &dns.Server{
		PacketConn: pc,
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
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
		}),
	}
	go func() {
		_ = upstream.ActivateAndServe()
	}()
	t.Cleanup(func() {
		_ = upstream.Shutdown()
	})

	handler := buildDnsHandler("udp", nil, recursor.BuildProxy(&recursor.Config{
		Timeout:  1,
		Attempts: 1,
		Upstream: []string{pc.LocalAddr().String()},
	}))
	req := new(dns.Msg)
	req.SetQuestion("baidu.com.", dns.TypeA)
	writer := &captureResponseWriter{addr: &net.UDPAddr{IP: net.ParseIP("10.0.0.2"), Port: 12345}}

	handler.ServeDNS(writer, req)

	if writer.msg == nil {
		t.Fatal("expect a response, got nil")
	}
	if writer.msg.Rcode != dns.RcodeServerFailure {
		t.Errorf("rcode = %s, want SERVFAIL", dns.RcodeToString[writer.msg.Rcode])
	}
	if len(writer.msg.Extra) != 0 {
		t.Errorf("extra records = %d, want no OPT for a non-EDNS client", len(writer.msg.Extra))
	}
}

func Test_dnsHandler_preprocess(t *testing.T) {
	type fields struct {
		searchNames []string
	}
	type args struct {
		qname string
	}
	tests := []struct {
		name   string
		fields fields
		args   args
		want   string
	}{
		{
			name: "",
			fields: fields{
				searchNames: []string{"polaris-system.svc.cluster.local", "svc.cluster.local", "cluster.local"},
			},
			args: args{
				qname: "polaris.polaris-system.polaris-system.svc.cluster.local.",
			},
			want: "polaris.polaris-system.",
		},
		{
			name: "",
			fields: fields{
				searchNames: []string{"polaris-system.svc.cluster.local.", "svc.cluster.local.", "cluster.local."},
			},
			args: args{
				qname: "polaris.polaris-system.polaris-system.svc.cluster.local.",
			},
			want: "polaris.polaris-system.",
		},
		{
			name: "",
			fields: fields{
				searchNames: []string{"polaris-system.svc.cluster.local.", "svc.cluster.local.", "cluster.local."},
			},
			args: args{
				qname: "polaris.polaris-system.",
			},
			want: "polaris.polaris-system.",
		},
		{
			name: "",
			fields: fields{
				searchNames: []string{"polaris-system.svc.cluster.local.", "svc.cluster.local.", "cluster.local."},
			},
			args: args{
				qname: "polaris.polaris-system.svc.cluster.local.",
			},
			want: "polaris.",
		},
		{
			name: "",
			fields: fields{
				searchNames: []string{"svc.cluster.local.", "polaris-system.svc.cluster.local.", "cluster.local."},
			},
			args: args{
				qname: "polaris.polaris-system.svc.cluster.local.",
			},
			want: "polaris.polaris-system.",
		},
		{
			name: "search suffix must start at a label boundary",
			fields: fields{
				searchNames: []string{"cluster.local."},
			},
			args: args{
				qname: "api.notcluster.local.",
			},
			want: "api.notcluster.local.",
		},
		{
			name: "strip suffix that starts at a label boundary",
			fields: fields{
				searchNames: []string{"cluster.local."},
			},
			args: args{
				qname: "api.cluster.local.",
			},
			want: "api.",
		},
		{
			name: "keep qname when it equals the search domain",
			fields: fields{
				searchNames: []string{"cluster.local."},
			},
			args: args{
				qname: "cluster.local.",
			},
			want: "cluster.local.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := &dnsHandler{
				recurseProxy: recursor.BuildProxy(&recursor.Config{
					Search: tt.fields.searchNames,
				}),
			}
			if got := d.Preprocess(tt.args.qname); got != tt.want {
				t.Errorf("dnsHandler.preprocess() = %v, want %v", got, tt.want)
			}
		})
	}
}
