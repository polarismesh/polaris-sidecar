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

package dnsagent

import (
	"context"
	"encoding/hex"
	"net"
	"testing"

	"github.com/miekg/dns"
	"github.com/polarismesh/polaris-go"
	"github.com/polarismesh/polaris-go/pkg/model"
	"github.com/stretchr/testify/assert"
)

type testInstance struct {
	model.Instance
	Host   string
	Weight int
}

func (i testInstance) GetHost() string {
	return i.Host
}

func (i testInstance) GetWeight() int {
	return i.Weight
}

type fakeConsumer struct {
	polaris.ConsumerAPI
	instances []model.Instance
	request   *polaris.GetInstancesRequest
}

func (c *fakeConsumer) GetInstances(req *polaris.GetInstancesRequest) (*model.InstancesResponse, error) {
	c.request = req
	return &model.InstancesResponse{Instances: c.instances}, nil
}

func TestServeDNSFiltersAddressFamilyBeforeLoadBalance(t *testing.T) {
	tests := []struct {
		name  string
		qtype uint16
		want  string
	}{
		{name: "A query keeps IPv4", qtype: dns.TypeA, want: "10.0.0.1"},
		{name: "AAAA query keeps IPv6", qtype: dns.TypeAAAA, want: "2001:db8::1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			consumer := &fakeConsumer{instances: []model.Instance{
				testInstance{Host: "2001:db8::1", Weight: 100},
				testInstance{Host: "10.0.0.1", Weight: 100},
			}}
			resolver := &resolverDiscovery{
				consumer:  consumer,
				suffix:    "polaris.",
				dnsTtl:    60,
				config:    &resolverConfig{},
				namespace: "default",
			}
			question := dns.Question{Name: "dual.polaris.", Qtype: tt.qtype, Qclass: dns.ClassINET}

			msg := resolver.ServeDNS(context.Background(), question, "dual.polaris.")

			if msg == nil {
				t.Fatal("expect a response, got nil")
			}
			if consumer.request == nil || consumer.request.Service != "dual" || consumer.request.Namespace != "default" {
				t.Fatalf("lookup request = %#v, want service dual in namespace default", consumer.request)
			}
			if len(msg.Answer) != 1 {
				t.Fatalf("answer records = %d, want 1", len(msg.Answer))
			}
			switch tt.qtype {
			case dns.TypeA:
				record, ok := msg.Answer[0].(*dns.A)
				if !ok {
					t.Fatalf("answer type = %T, want *dns.A", msg.Answer[0])
				}
				if record.A.String() != tt.want {
					t.Errorf("A record = %s, want %s", record.A, tt.want)
				}
			case dns.TypeAAAA:
				record, ok := msg.Answer[0].(*dns.AAAA)
				if !ok {
					t.Fatalf("answer type = %T, want *dns.AAAA", msg.Answer[0])
				}
				if record.AAAA.String() != tt.want {
					t.Errorf("AAAA record = %s, want %s", record.AAAA, tt.want)
				}
			}
		})
	}
}

func Test_encodeIPAsFqdn(t *testing.T) {
	type args struct {
		ip     net.IP
		svcKey *model.ServiceKey
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "test-ipv4",
			args: args{
				ip: net.ParseIP("127.0.0.1"),
				svcKey: &model.ServiceKey{
					Namespace: "default",
					Service:   "sidecar",
				},
			},
			want: "",
		},
		{
			name: "test-ipv6",
			args: args{
				ip: net.ParseIP("1050:0000:0000:0000:0005:0600:300c:326b"),
				svcKey: &model.ServiceKey{
					Namespace: "default",
					Service:   "sidecar",
				},
			},
			want: "",
		},
		{
			name: "test-ipv6",
			args: args{
				ip: net.ParseIP("1050:0:0:0:5:600:300c:326b"),
				svcKey: &model.ServiceKey{
					Namespace: "default",
					Service:   "sidecar",
				},
			},
			want: "",
		},
		{
			name: "test-ipv6",
			args: args{
				ip: net.ParseIP("ff06::c3"),
				svcKey: &model.ServiceKey{
					Namespace: "default",
					Service:   "sidecar",
				},
			},
			want: "",
		},
		{
			name: "test-ipv6",
			args: args{
				ip: net.ParseIP("::ffff:192.1.56.10"),
				svcKey: &model.ServiceKey{
					Namespace: "default",
					Service:   "sidecar",
				},
			},
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := encodeIPAsFqdn(tt.args.ip, *tt.args.svcKey)
			t.Log(got)

			ipStr := dns.SplitDomainName(got)[0]

			ret, err := hex.DecodeString(ipStr)
			assert.NoError(t, err)

			t.Log(net.IP(ret))

			assert.Equal(t, tt.args.ip, net.IP(ret))
		})
	}
}

func Test_matchIPQtype(t *testing.T) {
	tests := []struct {
		name  string
		ip    net.IP
		qtype uint16
		want  bool
	}{
		{name: "ipv4 for A", ip: net.ParseIP("10.0.0.1"), qtype: dns.TypeA, want: true},
		{name: "ipv6 for A", ip: net.ParseIP("2001:db8::1"), qtype: dns.TypeA, want: false},
		{name: "ipv4 for AAAA", ip: net.ParseIP("10.0.0.1"), qtype: dns.TypeAAAA, want: false},
		{name: "ipv6 for AAAA", ip: net.ParseIP("2001:db8::1"), qtype: dns.TypeAAAA, want: true},
		{name: "ipv4-mapped for A", ip: net.ParseIP("::ffff:10.0.0.1"), qtype: dns.TypeA, want: true},
		{name: "ipv6 for SRV", ip: net.ParseIP("2001:db8::1"), qtype: dns.TypeSRV, want: true},
		{name: "nil for A", ip: nil, qtype: dns.TypeA, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, matchIPQtype(tt.ip, tt.qtype))
		})
	}
}
