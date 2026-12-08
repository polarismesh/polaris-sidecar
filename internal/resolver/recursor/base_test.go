package recursor

import "testing"

func Test_needSkip(t *testing.T) {
	tests := []struct {
		name       string
		bindIP     string
		bindPort   int
		nameServer string
		want       bool
	}{
		{name: "exact IPv4 listen address", bindIP: "127.0.0.1", bindPort: 53, nameServer: "127.0.0.1", want: true},
		{name: "distinct IPv4 loopback resolver", bindIP: "127.0.0.1", bindPort: 53, nameServer: "127.0.0.53", want: false},
		{name: "distinct IPv6 loopback resolver", bindIP: "127.0.0.1", bindPort: 53, nameServer: "::1", want: false},
		{name: "IPv4 wildcard covers IPv4 loopback", bindIP: "0.0.0.0", bindPort: 53, nameServer: "127.0.0.53", want: true},
		{name: "IPv4 wildcard does not cover IPv6 loopback", bindIP: "0.0.0.0", bindPort: 53, nameServer: "::1", want: false},
		{name: "IPv6 wildcard covers IPv6 loopback", bindIP: "::", bindPort: 53, nameServer: "::1", want: true},
		{name: "IPv6 wildcard covers IPv4 loopback", bindIP: "::", bindPort: 53, nameServer: "127.0.0.53", want: true},
		{name: "IPv6 wildcard keeps public IPv6", bindIP: "::", bindPort: 53, nameServer: "2001:db8::1", want: false},
		{name: "different listen port", bindIP: "127.0.0.1", bindPort: 5353, nameServer: "127.0.0.1", want: false},
		{name: "non-loopback self address", bindIP: "10.0.0.1", bindPort: 53, nameServer: "10.0.0.1", want: true},
		{name: "public IPv4", bindIP: "127.0.0.1", bindPort: 53, nameServer: "192.168.0.10", want: false},
		{name: "public IPv6", bindIP: "127.0.0.1", bindPort: 53, nameServer: "2001:db8::1", want: false},
		{name: "hostname", bindIP: "127.0.0.1", bindPort: 53, nameServer: "dns.example", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := needSkip(tt.bindIP, tt.bindPort, tt.nameServer); got != tt.want {
				t.Errorf("needSkip(%q, %d, %q) = %t, want %t", tt.bindIP, tt.bindPort, tt.nameServer, got, tt.want)
			}
		})
	}
}

func Test_mergeUpstreamKeepsDistinctLoopbackNameservers(t *testing.T) {
	config := &Config{}
	nameServerMap := make(map[string]bool)

	config.mergeUpstream("127.0.0.1", 53, nameServerMap, []string{"127.0.0.1", "127.0.0.53", "::1", "2001:db8::1"})

	want := []string{"127.0.0.53:53", "[::1]:53", "[2001:db8::1]:53"}
	if len(config.Upstream) != len(want) {
		t.Fatalf("upstreams = %v, want %v", config.Upstream, want)
	}
	for i := range want {
		if config.Upstream[i] != want[i] {
			t.Errorf("upstream[%d] = %q, want %q", i, config.Upstream[i], want[i])
		}
	}
}
