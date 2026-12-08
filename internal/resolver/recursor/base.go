package recursor

import (
	"net"

	"github.com/miekg/dns"

	"github.com/polarismesh/polaris-sidecar/pkg/log"
	"github.com/polarismesh/polaris-sidecar/pkg/utils"
)

const (
	etcResolvConfPath = "/etc/resolv.conf"
)

// Config 递归代理配置
type Config struct {
	Search   []string // 搜索域列表（如 ["cluster.local", "svc.cluster.local"]）
	Timeout  int      // 单次查询超时（秒）
	Attempts int      // 最大重试次数
	Upstream []string // 上游DNS服务器（如 ["8.8.8.8:53", "1.1.1.1:53"]）
}

func InitRecurseConfig(bindIP string, bindPort int, timeout int, nameServers []string) (*Config, error) {
	if !utils.IsFile(etcResolvConfPath) {
		log.Infof("[recursor] /etc/resolv.conf is not exist, skip to parse it")
		return nil, nil
	}
	dnsConfig, err := dns.ClientConfigFromFile(etcResolvConfPath)
	if err != nil {
		log.Errorf("[recursor] failed to load /etc/resolv.conf: %v", err)
		return nil, err
	}
	log.Infof("[recursor] successfully loaded etcResolvConf:%s", utils.JsonString(dnsConfig))
	config := &Config{
		Timeout:  getBigger(timeout, dnsConfig.Timeout),
		Upstream: make([]string, 0),
	}
	nameServerMap := make(map[string]bool)
	// 优先将配置项里的 dns 服务器加入 upstream
	config.mergeUpstream(bindIP, bindPort, nameServerMap, nameServers)
	// 其次将本地配置的 dns 服务器加入 upstream
	config.mergeUpstream(bindIP, bindPort, nameServerMap, dnsConfig.Servers)
	// 补充其他配置
	config.fillByResolvConfig(dnsConfig)
	log.Infof("[recursor] init recursor proxy config: %v", config.String())
	return config, nil
}

func (r *Config) String() string {
	return utils.JsonString(r)
}

func (r *Config) fillByResolvConfig(dnsConfig *dns.ClientConfig) {
	r.Search = dnsConfig.Search
	r.Attempts = getBigger(dnsConfig.Attempts, len(r.Upstream))
}

func (r *Config) mergeUpstream(bindIP string, bindPort int, nameServerMap map[string]bool, nameServers []string) {
	for _, nameServer := range nameServers {
		if _, ok := nameServerMap[nameServer]; !ok && !needSkip(bindIP, bindPort, nameServer) {
			// 裸 IPv6 地址需要用方括号括起来，直接拼接端口会得到非法地址
			r.Upstream = append(r.Upstream, net.JoinHostPort(nameServer, "53"))
			nameServerMap[nameServer] = true
		}
	}
}

func getBigger(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func needSkip(bindIP string, bindPort int, nameServer string) bool {
	if bindPort != 53 {
		return false
	}
	listenIP := net.ParseIP(bindIP)
	nameServerIP := net.ParseIP(nameServer)
	if listenIP == nil || nameServerIP == nil {
		return false
	}
	if listenIP.IsUnspecified() {
		// 0.0.0.0 只覆盖 IPv4，:: 在 Go 的双栈监听下同时覆盖 IPv4 和 IPv6。
		if listenIP.To4() != nil {
			return nameServerIP.To4() != nil && nameServerIP.IsLoopback()
		}
		return nameServerIP.IsLoopback()
	}
	return nameServerIP.Equal(listenIP)
}
