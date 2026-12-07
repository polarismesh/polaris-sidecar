package recursor

import "testing"

func Test_needSkip(t *testing.T) {
	tests := []struct {
		name          string
		bindLocalhost bool
		nameServer    string
		want          bool
	}{
		{name: "IPv4 loopback", bindLocalhost: true, nameServer: "127.0.0.1", want: true},
		{name: "IPv6 loopback", bindLocalhost: true, nameServer: "::1", want: true},
		{name: "IPv4-mapped IPv6 loopback", bindLocalhost: true, nameServer: "::ffff:127.0.0.1", want: true},
		{name: "public IPv4", bindLocalhost: true, nameServer: "192.168.0.10", want: false},
		{name: "public IPv6", bindLocalhost: true, nameServer: "2001:db8::1", want: false},
		{name: "hostname", bindLocalhost: true, nameServer: "dns.example", want: false},
		{name: "loopback when binding non-local", bindLocalhost: false, nameServer: "127.0.0.1", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := needSkip(tt.bindLocalhost, tt.nameServer); got != tt.want {
				t.Errorf("needSkip(%t, %q) = %t, want %t", tt.bindLocalhost, tt.nameServer, got, tt.want)
			}
		})
	}
}

func Test_mergeUpstreamSkipsLoopbackNameservers(t *testing.T) {
	config := &Config{}
	nameServerMap := make(map[string]bool)

	config.mergeUpstream(true, nameServerMap, []string{"::1", "127.0.0.1", "2001:db8::1"})

	if len(config.Upstream) != 1 {
		t.Fatalf("upstreams = %v, want only the public IPv6 nameserver", config.Upstream)
	}
	if config.Upstream[0] != "[2001:db8::1]:53" {
		t.Errorf("upstream = %q, want [2001:db8::1]:53", config.Upstream[0])
	}
}
