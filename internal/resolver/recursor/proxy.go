package recursor

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"

	"github.com/polarismesh/polaris-sidecar/pkg/constants"
	"github.com/polarismesh/polaris-sidecar/pkg/log"
)

type Proxy struct {
	config Config
	rotate *RotatingUpstream
}

type RotatingUpstream struct {
	servers []string
	index   int
	mu      sync.Mutex
}

func BuildProxy(r *Config) *Proxy {
	if r == nil {
		return nil
	}
	return &Proxy{
		config: *r,
		rotate: &RotatingUpstream{
			servers: r.Upstream,
		},
	}
}

func (p *Proxy) GetSearch() []string {
	return p.config.Search
}

// Next 返回本次请求要依次尝试的上游列表。起始下标每调用一次轮转一位，
// 让不同请求从不同上游开始，单次请求内部则按固定顺序覆盖所有备用上游。
func (r *RotatingUpstream) Next() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.servers) == 0 {
		return nil
	}
	servers := make([]string, 0, len(r.servers))
	for i := range r.servers {
		servers = append(servers, r.servers[(r.index+i)%len(r.servers)])
	}
	r.index = (r.index + 1) % len(r.servers)
	return servers
}

// HandleDNS 按客户端发来的原始 Question 递归转发 DNS 请求
func (p *Proxy) HandleDNS(protocol string, w dns.ResponseWriter, r *dns.Msg) *dns.Msg {
	if p == nil {
		log.Infof("[recursor] recursor is not configured, return nil")
		return nil
	}
	if len(r.Question) == 0 {
		log.Warnf("[recursor] ignore dns request without question")
		return nil
	}
	servers := p.rotate.Next()
	if len(servers) == 0 {
		log.Warnf("[recursor] no upstream nameserver configured, question: %s", r.Question[0].String())
		return nil
	}
	startTime := time.Now()
	clientAddr := w.RemoteAddr()
	q := r.Question[0]
	// 确定协议类型
	network := constants.UdpProtocol
	if _, isTCP := clientAddr.(*net.TCPAddr); isTCP {
		network = constants.TcpProtocol
	}
	// 客户端的 resolver 已经按自己的 ndots 和 search 展开过域名，这里必须原样转发 Question。
	// 再次拼接搜索域会把 baidu.com. 这类绝对域名改写成集群内不存在的域名。
	req := r.Copy()
	client := &dns.Client{
		Net:     network,
		Timeout: time.Duration(p.config.Timeout) * time.Second,
		// 仅作为独立接收缓冲，发给上游的 OPT 仍保留客户端声明的大小
		UDPSize: dns.MaxMsgSize,
	}
	// 至少把每个上游都尝试一次，保证首个上游不可用时备用上游能接上
	attempts := p.config.Attempts
	if attempts < len(servers) {
		attempts = len(servers)
	}
	for i := 0; i < attempts; i++ {
		upstream := servers[i%len(servers)]
		resp, rtt, err := exchangeWithLargeReadBuffer(client, req, upstream)
		resInfo := fmt.Sprintf("upstream: %s, rtt: %s, err:%v, question: %s, code:%s，protocol: %s,"+
			"client_addr: %s, network:%s, latency: %s", upstream, rtt, err, q.String(),
			getDnsMsgCode(resp), protocol, clientAddr.String(), network, time.Since(startTime).String())
		if err != nil {
			log.Warnf("[recursor] query upstream failed, info:%s", resInfo)
			continue
		}
		if !isValidUpstreamResp(resp, req) {
			log.Warnf("[recursor] ignore upstream response mismatch with request, info:%s", resInfo)
			continue
		}
		if isRetryableRcode(resp.Rcode) {
			// SERVFAIL、REFUSED 等只说明这台服务器无法应答，继续尝试下一个上游
			log.Warnf("[recursor] need retry for dns rcode not pass, info:%s", resInfo)
			continue
		}
		if r.IsEdns0() == nil && resp.Rcode > 0xF {
			// 扩展 RCODE 只能编码在 OPT 中，非 EDNS 客户端无法接收这种应答。
			// 把当前上游视为不可用，继续尝试备用上游，全部失败后由上层返回 SERVFAIL。
			log.Warnf("[recursor] drop extended rcode for non-edns client, info:%s", resInfo)
			continue
		}
		if resp.Truncated {
			// 保留 TC，客户端会按需用 TCP 重试
			log.Infof("[recursor] return truncated response, info:%s", resInfo)
			return resp
		}
		// NOERROR、NXDOMAIN 以及 BADCOOKIE 等扩展返回码都是上游给出的最终结论，原样返回
		log.Infof("[recursor] return upstream response, info:%s", resInfo)
		return resp
	}
	log.Warnf("[recursor] all upstream attempts failed, question: %s, attempts: %d", q.String(), attempts)
	return nil
}

// exchangeWithLargeReadBuffer 保留请求中的客户端 EDNS 大小，仅把本地 UDP 读缓冲扩大。
// dns.Client.Exchange 会用请求 OPT 覆盖连接的 UDPSize，导致大应答在读取阶段失败，
// 因此这里单独控制连接的读取缓冲。
func exchangeWithLargeReadBuffer(client *dns.Client, req *dns.Msg, upstream string) (*dns.Msg, time.Duration, error) {
	conn, err := client.Dial(upstream)
	if err != nil {
		return nil, 0, err
	}
	defer func() {
		_ = conn.Close()
	}()

	conn.TsigSecret = client.TsigSecret
	conn.TsigProvider = client.TsigProvider
	timeout := client.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	deadline := time.Now().Add(timeout)
	if err := conn.SetWriteDeadline(deadline); err != nil {
		return nil, 0, err
	}
	if err := conn.SetReadDeadline(deadline); err != nil {
		return nil, 0, err
	}

	start := time.Now()
	if err := conn.WriteMsg(req); err != nil {
		return nil, 0, err
	}
	if client.Net == "" || client.Net == constants.UdpProtocol {
		conn.UDPSize = dns.MaxMsgSize
	}
	for {
		resp, err := conn.ReadMsg()
		if err != nil {
			return nil, time.Since(start), err
		}
		if resp.Id == req.Id {
			return resp, time.Since(start), nil
		}
	}
}

// isValidUpstreamResp 校验上游应答与本次请求匹配，避免把串线的应答交给客户端
func isValidUpstreamResp(resp, req *dns.Msg) bool {
	if resp == nil || !resp.Response || resp.Opcode != req.Opcode {
		return false
	}
	if len(resp.Question) != 1 || len(req.Question) != 1 {
		return false
	}
	got, want := resp.Question[0], req.Question[0]
	return got.Qtype == want.Qtype && got.Qclass == want.Qclass && strings.EqualFold(got.Name, want.Name)
}

// isRetryableRcode 判断返回码是否表示当前上游无法完成解析，换一台上游可能成功
func isRetryableRcode(rcode int) bool {
	switch rcode {
	case dns.RcodeFormatError, dns.RcodeServerFailure, dns.RcodeNotImplemented, dns.RcodeRefused:
		return true
	}
	return false
}

func getDnsMsgCode(r *dns.Msg) string {
	if r == nil {
		return "<nil>"
	}
	return fmt.Sprintf("code:%s", dns.RcodeToString[r.Rcode])
}
