package common

import (
	"github.com/miekg/dns"

	"github.com/polarismesh/polaris-sidecar/pkg/constants"
	"github.com/polarismesh/polaris-sidecar/pkg/log"
)

// WriteDnsCode 失败时返回响应码
func WriteDnsCode(protocol string, w dns.ResponseWriter, r *dns.Msg, code int) {
	msg := &dns.Msg{}
	msg.SetReply(r)
	msg.RecursionDesired = true
	msg.RecursionAvailable = true
	msg.Rcode = code
	if edns := r.IsEdns0(); edns != nil {
		setEDNS(r, msg, true)
		log.Infof("[resolver] write dns response message with edns0")
	}
	msg.Truncate(size(protocol, r))
	log.Errorf("[resolver] dns resolve failed, code: %s, req:%s, resp:%s",
		dns.RcodeToString[code], r.String(), msg.String())
	err := w.WriteMsg(msg)
	if nil != err {
		log.Errorf("[resolver] fail to write dns response message, err: %v", err)
	}
}

// WriteDnsResponse 本地解析成功时返回响应
func WriteDnsResponse(protocol string, w dns.ResponseWriter, r *dns.Msg, msg *dns.Msg) {
	// 保存原始响应码，因为 SetReply 会将 Rcode 重置为 NOERROR
	originalRcode := msg.Rcode
	msg.SetReply(r)
	msg.Rcode = originalRcode
	msg.Authoritative = true
	// nslookup 默认会发送递归请求，这里需要设置为可递归, 否则会导致nslookup请求失败
	msg.RecursionAvailable = true
	if edns := r.IsEdns0(); edns != nil {
		setEDNS(r, msg, true)
	}
	msg.Truncate(size(protocol, r))
	log.Infof("[resolver] dns resolve succeed, code: %s, req:%s, resp:%s",
		dns.RcodeToString[msg.Rcode], r.String(), msg.String())
	err := w.WriteMsg(msg)
	if nil != err {
		log.Errorf("[resolver] fail to write dns response message, err: %v", err)
	}
}

// WriteDnsUpstreamResponse 返回上游递归 DNS 的应答。上游报文本身已经是完整应答，
// 这里只同步与客户端事务相关的头部字段，保留上游的 Rcode、记录、AA/RA 以及 EDNS 状态。
func WriteDnsUpstreamResponse(protocol string, w dns.ResponseWriter, r *dns.Msg, msg *dns.Msg) {
	msg.Id = r.Id
	msg.Response = true
	msg.Opcode = r.Opcode
	msg.RecursionDesired = r.RecursionDesired
	msg.CheckingDisabled = r.CheckingDisabled
	if len(msg.Question) == 0 {
		msg.Question = []dns.Question{r.Question[0]}
	}
	normalizeUpstreamEDNS(r, msg)
	truncateResponse(protocol, r, msg)
	log.Infof("[resolver] dns resolve succeed, code: %s, req:%s, resp:%s",
		dns.RcodeToString[msg.Rcode], r.String(), msg.String())
	err := w.WriteMsg(msg)
	if nil != err {
		log.Errorf("[resolver] fail to write dns response message, err: %v", err)
	}
}

// normalizeUpstreamEDNS 保证返回给客户端的应答最多只有一条 OPT。
// 客户端启用 EDNS 时保留上游协商出的 OPT，上游没有返回时补一条；
// 客户端未启用 EDNS 时不返回 OPT。
func normalizeUpstreamEDNS(request, response *dns.Msg) {
	var upstreamEDNS *dns.OPT
	// 原地过滤掉所有 OPT，OPT 必须重新追加到 Additional 末尾
	kept := response.Extra[:0]
	for _, rr := range response.Extra {
		if opt, ok := rr.(*dns.OPT); ok {
			if upstreamEDNS == nil {
				upstreamEDNS = opt
			}
			continue
		}
		kept = append(kept, rr)
	}
	response.Extra = kept
	if request.IsEdns0() == nil {
		return
	}
	if upstreamEDNS == nil {
		// 上游未返回 EDNS，按客户端请求补一条，用于声明 UDP 接收上限
		setEDNS(request, response, false)
		return
	}
	response.Extra = append(response.Extra, upstreamEDNS)
}

// truncateResponse 在客户端声明的 UDP 大小内截断应答。
// Msg.Truncate 会完整保留 OPT，若上游 OPT 自身过大，需要先去掉 Padding 等非必要选项，
// 仍超限时回退为只含最小 OPT 的 TC 响应。
func truncateResponse(protocol string, request, response *dns.Msg) {
	limit := size(protocol, request)
	response.Truncate(limit)
	if packed, err := response.Pack(); err == nil && len(packed) <= limit {
		return
	}

	if opt := response.IsEdns0(); opt != nil {
		opt.Option = removePaddingOptions(opt.Option)
	}
	response.Truncate(limit)
	if packed, err := response.Pack(); err == nil && len(packed) <= limit {
		return
	}

	requestEDNS := request.IsEdns0()
	if requestEDNS == nil {
		return
	}
	minimalEDNS := new(dns.OPT)
	minimalEDNS.Hdr.Name = "."
	minimalEDNS.Hdr.Rrtype = dns.TypeOPT
	minimalEDNS.SetUDPSize(requestEDNS.UDPSize())
	if requestEDNS.Do() {
		minimalEDNS.SetDo()
	}
	response.Answer = nil
	response.Ns = nil
	response.Extra = []dns.RR{minimalEDNS}
	response.Truncated = true
	response.Truncate(limit)
}

func removePaddingOptions(options []dns.EDNS0) []dns.EDNS0 {
	kept := options[:0]
	for _, option := range options {
		if _, ok := option.(*dns.EDNS0_PADDING); !ok {
			kept = append(kept, option)
		}
	}
	return kept
}

// Size returns if buffer size *advertised* in the requests OPT record.
// Or when the request was over TCP, we return the maximum allowed size of 64K.
func size(proto string, r *dns.Msg) int {
	size := uint16(0)
	if o := r.IsEdns0(); o != nil {
		size = o.UDPSize()
	}

	// normalize size
	size = ednsSize(proto, size)
	return int(size)
}

// ednsSize returns a normalized size based on proto.
func ednsSize(proto string, size uint16) uint16 {
	if proto == constants.TcpProtocol {
		return dns.MaxMsgSize
	}
	if size < dns.MinMsgSize {
		return dns.MinMsgSize
	}
	return size
}

func ednsSubnetForRequest(req *dns.Msg) *dns.EDNS0_SUBNET {
	// IsEdns0 returns the EDNS RR if present or nil otherwise
	edns := req.IsEdns0()

	if edns == nil {
		return nil
	}

	for _, o := range edns.Option {
		if subnet, ok := o.(*dns.EDNS0_SUBNET); ok {
			return subnet
		}
	}

	return nil
}

// setEDNS is used to set the responses EDNS size headers and
// possibly the ECS headers as well if they were present in the
// original request
func setEDNS(request *dns.Msg, response *dns.Msg, ecsGlobal bool) {
	edns := request.IsEdns0()
	if edns == nil {
		return
	}

	// cannot just use the SetEdns0 function as we need to embed
	// the ECS option as well
	ednsResp := new(dns.OPT)
	ednsResp.Hdr.Name = "."
	ednsResp.Hdr.Rrtype = dns.TypeOPT
	ednsResp.SetUDPSize(edns.UDPSize())

	// Setup the ECS option if present
	if subnet := ednsSubnetForRequest(request); subnet != nil {
		subOp := new(dns.EDNS0_SUBNET)
		subOp.Code = dns.EDNS0SUBNET
		subOp.Family = subnet.Family
		subOp.Address = subnet.Address
		subOp.SourceNetmask = subnet.SourceNetmask
		if c := response.Rcode; ecsGlobal || c == dns.RcodeNameError || c == dns.RcodeServerFailure ||
			c == dns.RcodeRefused || c == dns.RcodeNotImplemented {
			// reply is globally valid and should be cached accordingly
			subOp.SourceScope = 0
		} else {
			// reply is only valid for the subnet it was queried with
			subOp.SourceScope = subnet.SourceNetmask
		}
		ednsResp.Option = append(ednsResp.Option, subOp)
	}

	response.Extra = append(response.Extra, ednsResp)
}
