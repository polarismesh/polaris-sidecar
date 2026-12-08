# Polaris Sidecar 用户指南

Polaris Sidecar 是部署在业务主机或 Pod 侧的本地代理，当前提供两类能力：

1. **Local DNS**：通过 DNS 查询从 Polaris 获取服务实例地址，支持 A、AAAA 和 SRV。
2. **Mesh**：为 Envoy 等数据面提供 DNS、mTLS、指标上报和限流配套能力。

两类能力可以独立配置，也可以在同一进程中同时启用。Mesh 相关能力当前均属于实验性 Beta 功能。

## Beta 功能警告

> **实验性 Beta 警告**
>
> **Mesh 是实验性阶段的 Beta 功能，功能尚不完整，请勿用于生产环境。**
>
> Mesh 相关能力包括但不限于 `meshproxy`、Envoy 流量劫持、mTLS/SDS、Mesh 指标上报和 Envoy RLS。Beta 阶段的配置项、默认值、端口、资源格式、协议行为和兼容性都可能变化，升级前必须重新验证。
>
> Local DNS 不在上述 Mesh Beta 警告范围内，但生产接入仍应结合目标版本、集群环境和发布说明完成完整验收。

本文中的 Mesh 示例仅用于开发和测试环境。生产环境不应启用 Mesh，也不应依赖其可用性、兼容性或故障恢复行为。

## 选择使用模式

| 模式 | 主要作用 | 当前状态 | 是否负责流量劫持 |
| --- | --- | --- | --- |
| Local DNS | 将 Polaris 服务解析为实例 IP 或 SRV 记录 | 支持 | 否 |
| Mesh | 为 Envoy 提供虚拟 IP DNS、mTLS、指标和限流能力 | 实验性 Beta，请勿用于生产 | `polaris-sidecar` 本身不负责，需要 Envoy 和流量劫持配置 |

典型选择：

- 只希望通过域名访问 Polaris 服务：启用 `dnsagent`。
- 进行 Mesh Beta 验证：使用 `polaris-controller` 的 Mesh 注入，或由自有平台同时配置 `polaris-sidecar`、Envoy 和流量劫持。
- 只单独启动 `polaris-sidecar` 并启用 `meshproxy`：只能获得 Mesh 所需的 DNS 等配套能力，**不代表业务流量已被劫持或治理**。

## 组件关系

![DNS 接入架构](./image/dns-agent-architecture.png)

图中展示的是 Local DNS 接入链路：

- 虚拟机场景由 `/etc/resolv.conf` 将 DNS 请求发送到本机 `polaris-sidecar:53`。
- Kubernetes 场景由 `polaris-controller` 注入 `polaris-sidecar` 和 init container；init container 配置 iptables，将业务容器的 UDP/TCP DNS 请求从 `53` 重定向到 Sidecar 的 `15053` 端口。
- 两种场景都由 `dnsagent` 查询 Polaris，返回一个经过健康、路由和权重筛选的实例地址。
- Polaris 未命中且开启递归时，Sidecar 将原始 DNS Question 转发到上游 DNS。

`polaris-sidecar` 负责 DNS 和 Mesh 配套服务。Envoy 的启动、XDS 下发、iptables 重定向和业务容器注入通常由 `polaris-controller` 或其他平台组件负责。相关注入规则、Annotation 和验证方法请参考 [Polaris Controller 用户指南](https://github.com/polarismesh/polaris-controller/blob/main/docs/README.md)。

## 前提条件

### 通用条件

- 已安装并可访问 Polaris Server，Sidecar 默认使用 `8091` 端口连接 Polaris gRPC 服务。
- 目标域名使用小写服务名和 Namespace。DNS 名称不区分大小写，但应避免依赖大小写差异进行服务寻址。
- 宿主机或 Pod 可以监听 `53/tcp` 和 `53/udp`，或为 Sidecar 配置其他可用端口。
- 监听 `53` 端口通常需要 root 权限或 `CAP_NET_BIND_SERVICE` 能力。
- Sidecar 运行目录可写，用于日志和 Mesh Unix Socket。

### Mesh Beta 额外条件

- 已部署可用的 Envoy，并由平台完成流量劫持和 XDS 配置。
- 启用 mTLS 时可访问 Polaris CA Server，并正确配置 CA 地址、Namespace 和 ServiceAccount。
- 使用 Envoy RLS 时，Envoy 与 Sidecar 的 RLS Socket、TLS 和限流规则保持一致。
- 已完成测试环境验收、回滚方案和故障演练，且明确不会将 Beta 配置用于生产。

## 配置优先级

配置按以下顺序合并，后者覆盖前者：

1. 内置默认值。
2. YAML 配置文件。
3. 环境变量。
4. 命令行参数。

默认配置文件名为 `polaris-sidecar.yaml`。配置文件中可以使用 `${ENV_NAME}` 形式引用环境变量。

## 最小配置

以下配置只启用 Local DNS：

```yaml
polaris:
  addresses:
    - 10.0.0.10:8091

bind: 0.0.0.0
port: 53
namespace: default

resolvers:
  - name: dnsagent
    dns_ttl: 10
    enable: true
    suffix: "."
    option:
      route_labels: ""

  - name: meshproxy
    dns_ttl: 120
    enable: false
    option:
      reload_interval_sec: 30
      dns_answer_ip: 10.4.4.4
      recursion_available: true

recurse:
  enable: true
  timeoutSec: 1
```

说明：

- `polaris.addresses` 是 Polaris Server 地址，必须包含 gRPC 端口。
- `namespace` 是未在查询域名中指定 Namespace 时使用的默认 Namespace。
- `dnsagent.suffix` 为 `"."` 时，标准查询格式为 `<service>.<namespace>`。
- `meshproxy` 默认关闭，Beta 验证时按后文单独启用。
- `recurse.enable` 开启后，Polaris 未命中或查询失败时会转发到本地 `resolv.conf` 中的上游 DNS。

## 命令行参数

```text
polaris-sidecar start [flags]
```

| 参数 | 作用 | 示例 |
| --- | --- | --- |
| `-c, --config-file` | 指定配置文件路径 | `-c /etc/polaris-sidecar/polaris-sidecar.yaml` |
| `-b, --bind` | 指定监听地址 | `-b 0.0.0.0` |
| `-p, --port` | 指定 DNS 监听端口 | `-p 53` |
| `-l, --log-level` | 指定日志级别 | `-l info` |
| `-r, --recurse-enabled` | 开启或关闭递归转发 | `-r true` |
| `-d, --dnsagent-enabled` | 开启或关闭 Local DNS | `-d true` |
| `-o, --dnsagent-route-labels` | 指定 DNS 路由标签 | `-o env:prod` |
| `-m, --meshproxy-enabled` | 开启或关闭 Mesh DNS | `-m false` |

布尔参数在命令行中以字符串形式传入，应使用 `true` 或 `false`。

## 环境变量

### 通用配置

| 环境变量 | 对应配置 |
| --- | --- |
| `POLARIS_ADDRESS` | `polaris.addresses`，多个地址使用英文逗号分隔 |
| `SIDECAR_BIND` | `bind` |
| `SIDECAR_PORT` | `port` |
| `SIDECAR_NAMESPACE` | `namespace` |
| `SIDECAR_REGION` | 地域 Region |
| `SIDECAR_ZONE` | 地域 Zone |
| `SIDECAR_CAMPUS` | 地域 Campus |
| `SIDECAR_NEARBY_MATCH_LEVEL` | `polaris.nearby_match_level`，支持 `region`、`zone`、`campus` |
| `SIDECAR_RECURSE_ENABLE` | `recurse.enable` |
| `SIDECAR_RECURSE_TIMEOUT` | `recurse.timeoutSec` |

### 日志配置

| 环境变量 | 对应配置 |
| --- | --- |
| `SIDECAR_LOG_LEVEL` | `logger.output_level` |
| `SIDECAR_LOG_ROTATE_OUTPUT_PATH` | `logger.rotate_output_path` |
| `SIDECAR_LOG_ERROR_ROTATE_OUTPUT_PATH` | `logger.error_rotate_output_path` |
| `SIDECAR_LOG_ROTATION_MAX_SIZE` | `logger.rotation_max_size` |
| `SIDECAR_LOG_ROTATION_MAX_BACKUPS` | `logger.rotation_max_backups` |
| `SIDECAR_LOG_ROTATION_MAX_AGE` | `logger.rotation_max_age` |

### Local DNS 配置

| 环境变量 | 对应配置 |
| --- | --- |
| `SIDECAR_DNS_ENABLE` | `dnsagent.enable` |
| `SIDECAR_DNS_TTL` | `dnsagent.dns_ttl` |
| `SIDECAR_DNS_SUFFIX` | `dnsagent.suffix` |
| `SIDECAR_DNS_ROUTE_LABELS` | `dnsagent.option.route_labels` |

### Mesh Beta 配置

| 环境变量 | 对应配置 |
| --- | --- |
| `SIDECAR_MESH_ENABLE` | `meshproxy.enable` |
| `SIDECAR_MESH_TTL` | `meshproxy.dns_ttl` |
| `SIDECAR_MESH_RELOAD_INTERVAL` | `meshproxy.option.reload_interval_sec` |
| `SIDECAR_MESH_ANSWER_IP` | `meshproxy.option.dns_answer_ip` |
| `SIDECAR_MTLS_ENABLE` | `mesh.mtls.enable` |
| `SIDECAR_MTLS_CA_SERVER` | `mesh.mtls.ca_server` |
| `SIDECAR_RLS_ENABLE` | `mesh.ratelimit.enable` |
| `SIDECAR_METRIC_ENABLE` | `mesh.metrics.enable` |
| `SIDECAR_METRIC_LISTEN_PORT` | `mesh.metrics.port` |

## 虚拟机部署 Local DNS

### 1. 下载并解压

从 [Releases](https://github.com/polarismesh/polaris-sidecar/releases) 下载与操作系统和 CPU 架构匹配的安装包：

```shell
unzip polaris-sidecar-release_<version>.<os>.<arch>.zip
cd polaris-sidecar-release_<version>.<os>.<arch>
```

确认版本和帮助信息：

```shell
./polaris-sidecar version
./polaris-sidecar start --help
```

### 2. 修改配置

编辑解压目录中的 `polaris-sidecar.yaml`，至少确认以下配置：

```yaml
polaris:
  addresses:
    - 10.0.0.10:8091

bind: 0.0.0.0
port: 53
namespace: default

resolvers:
  - name: dnsagent
    dns_ttl: 10
    enable: true
    suffix: "."
  - name: meshproxy
    dns_ttl: 120
    enable: false

recurse:
  enable: true
  timeoutSec: 1
```

如果使用仓库中的示例配置，`${POLARIS_ADDRESS}`、`${REGION}`、`${ZONE}` 和 `${CAMPUS}` 会在启动时展开。直接编辑为实际值可以避免环境变量未设置时得到空配置。

### 3. 启动和停止

```shell
bash tool/start.sh
bash tool/p.sh
```

停止 Sidecar：

```shell
bash tool/stop.sh
```

默认日志位置为：

```text
logs/polaris-sidecar.log
logs/polaris-sidecar-error.log
```

### 4. 配置系统 DNS

先备份 `/etc/resolv.conf`，再将 Sidecar 地址放在原上游 DNS 之前：

```text
nameserver 127.0.0.1
nameserver 10.0.0.2
nameserver 10.0.0.3
```

注意事项：

- 保留原上游 DNS，避免递归查询外部域名时没有可用上游。
- 使用 `systemd-resolved` 或 NetworkManager 管理 DNS 的主机，应通过其配置接口修改 DNS，避免 `/etc/resolv.conf` 被自动覆盖。
- 如果 Sidecar 监听的不是 `53` 端口，必须使用支持自定义 DNS 端口的客户端或查询工具。

### 5. 验证

```shell
dig @127.0.0.1 A polaris.checker.polaris +short
dig @127.0.0.1 SRV polaris.checker.polaris +short
dig @127.0.0.1 A example.com +short
```

预期结果：

- Polaris 服务查询返回健康实例地址。
- SRV 查询返回优先级、权重、端口和实例目标。
- 外部域名在开启递归且上游可用时正常返回。

## Kubernetes 接入

Kubernetes 环境推荐通过 `polaris-controller` 注入 Sidecar，由 controller 负责 Pod 注入、Sidecar 参数和 Mesh 数据面配置。不要在未确认 Webhook、Envoy、iptables 和 Sidecar 配置的情况下手工拼装 Mesh 流量链路。

### DNS 模式

使用 controller 注入 DNS Sidecar 的典型配置如下：

```shell
kubectl label namespace demo polarismesh.cn/inject=enabled
kubectl label namespace demo polaris-sidecar-mode=dns
```

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: demo
spec:
  selector:
    matchLabels:
      app: demo
  template:
    metadata:
      labels:
        app: demo
      annotations:
        polarismesh.cn/inject: "true"
    spec:
      containers:
        - name: app
          image: example/demo:latest
```

说明：

- `polarismesh.cn/inject=enabled` 是当前推荐的 Webhook 命中方式。
- 旧版本清单中的 `polaris-injection=enabled` 仍可能被兼容，但新接入不应再使用。
- `polaris-sidecar-mode=dns` 指定 Namespace 的默认注入模式；Pod 级模式配置会覆盖 Namespace 默认值。
- controller 注入的 DNS Sidecar 监听 `15053`，init container 会把业务容器的 DNS 请求从 `53` 重定向到该端口。业务应用仍按标准端口 `53` 查询 DNS，不需要感知 Sidecar 端口。

以 controller 实际版本支持的 Label、Annotation 和 Webhook 获取规则为准。

### 通过 `sidecarConfig` 调整 DNS 参数

controller 支持通过 Pod Annotation `polarismesh.cn/sidecarConfig` 下发 JSON 配置：

```yaml
spec:
  template:
    metadata:
      labels:
        env: dev
      annotations:
        polarismesh.cn/sidecarConfig: |
          {
            "recurse": {
              "enabled": true,
              "timeout": 5
            },
            "dns": {
              "suffix": ".dns-test",
              "ttl": 3
            },
            "location": {
              "region": "huanan",
              "zone": "ap-guangzhou",
              "campus": "ap-guangzhou-6",
              "match_level": "campus"
            },
            "log": {
              "output_level": "info",
              "rotation_max_size": 100,
              "rotation_max_age": 7,
              "rotation_max_backups": 10
            }
          }
```

字段说明：

| 字段 | 说明 |
| --- | --- |
| `recurse.enabled` | 是否开启递归查询 |
| `recurse.timeout` | 上游 DNS 查询超时，单位为秒 |
| `dns.suffix` | Local DNS 解析后缀；配置 `.dns-test` 后，查询格式为 `<service>.<namespace>.dns-test` |
| `dns.ttl` | DNS 记录 TTL，必须大于 0 |
| `location.region`、`zone`、`campus` | Sidecar 所在地域 |
| `location.match_level` | 就近路由级别，支持 `region`、`zone`、`campus` |
| `log.*` | Sidecar 日志级别和轮转参数 |

修改 `sidecarConfig` 后需要重建 Pod 才会重新注入环境变量。JSON 格式非法时，controller 的注入会失败。

### Mesh 模式

> **再次提醒：Mesh 是实验性阶段的 Beta 功能，请勿用于生产环境。**

以下配置只用于测试环境：

```shell
kubectl label namespace demo polarismesh.cn/inject=enabled
kubectl label namespace demo polaris-sidecar-mode=mesh
```

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: demo
spec:
  selector:
    matchLabels:
      app: demo
  template:
    metadata:
      labels:
        app: demo
      annotations:
        polarismesh.cn/inject: "true"
        polarismesh.cn/tls-mode: strict
        polarismesh.cn/includeInboundPorts: "*"
        polarismesh.cn/excludeInboundPorts: "15985,50000,15053,8080"
    spec:
      containers:
        - name: app
          image: example/demo:latest
          ports:
            - containerPort: 8080
```

Mesh 注入规则、流量劫持端口、mTLS 和资源覆盖参数请参考 [Polaris Controller 用户指南](https://github.com/polarismesh/polaris-controller/blob/main/docs/README.md)。

### 仓库内示例清单

| 文件 | 用途 |
| --- | --- |
| `deploy/k8s/configmap-polaris-sidecar.yaml` | Sidecar 配置示例 |
| `deploy/k8s/deployment-dnsagent.yaml` | DNS Sidecar Deployment 示例 |
| `deploy/k8s/job-test.yaml` | DNS 查询 Job 示例 |

这些清单是组件示例，不是完整的跨集群安装包。直接使用 `deployment-dnsagent.yaml` 前，需要确认 `polaris-client-config`、`polaris-sidecar-config`、Polaris 连通性和集群 DNS 配置均已就绪。

## DNS 查询规则

### 域名格式

当 `dnsagent.suffix` 为 `"."` 时：

```text
<service>.<namespace>
```

示例：

```text
polaris.checker.polaris
```

表示：

- Service：`polaris.checker`
- Namespace：`polaris`

不带 Namespace 的查询使用 `namespace` 配置：

```text
<service>
```

表示在 Sidecar 配置的默认 Namespace 中查询该 Service。

### 返回行为

- A 查询只从 IPv4 实例中选择结果。
- AAAA 查询只从 IPv6 实例中选择结果。
- A 和 AAAA 查询在完成健康、隔离和路由筛选后，按实例权重选择一条记录返回。
- SRV 查询返回实例端口和实例目标，目标地址再通过 A/AAAA 解析。
- 没有符合条件的实例时，Local DNS 不返回本地结果，并在递归开启时尝试上游 DNS。
- 未开启递归且所有解析器都未命中时，Sidecar 返回 `SERVFAIL`。

如果使用的客户端会缓存 DNS，应结合 `dns_ttl` 和业务故障切换要求设置缓存时间。

### 标签路由

`route_labels` 的格式为：

```text
key1:value1,key2:value2
```

示例：

```yaml
resolvers:
  - name: dnsagent
    dns_ttl: 10
    enable: true
    suffix: "."
    option:
      route_labels: "env:prod,zone:zone-a"
```

这些标签作为查询 Polaris 时的路由上下文。最终命中哪些实例仍由 Polaris 路由规则、健康状态、隔离状态和实例权重决定，不等同于在客户端做简单字符串过滤。

在 Kubernetes DNS 模式下，controller 会将 Pod Label 自动转换为 Sidecar 的 `route_labels`。例如：

```yaml
metadata:
  labels:
    env: dev
    zone: zone-a
```

生成的静态路由标签等价于：

```text
env:dev,zone:zone-a
```

修改 Pod Label 后应重建 Pod，使新的标签重新注入 Sidecar。当前只支持基于静态标签的动态路由，不支持根据单个 DNS 请求动态改变路由条件。

### 搜索域

开启递归后，Sidecar 会读取本地 `resolv.conf` 的搜索域。如果查询名以搜索域结尾，会先去掉搜索域再尝试 Polaris 解析。例如：

```text
svc.ns.svc.cluster.local.
```

在搜索域包含 `svc.cluster.local` 时，可以按以下格式查询 Polaris：

```text
svc.ns
```

解析未命中后再按原始 DNS Question 转发上游，避免再次拼接搜索域。

## 完整配置示例

以下配置只用于说明字段，Mesh 部分默认关闭：

```yaml
logger:
  output_paths:
    - stdout
  error_output_paths:
    - stderr
  rotate_output_path: logs/polaris-sidecar.log
  error_rotate_output_path: logs/polaris-sidecar-error.log
  rotation_max_size: 100
  rotation_max_backups: 10
  rotation_max_age: 7
  output_level: info

polaris:
  addresses:
    - 10.0.0.10:8091
  location:
    providers:
      - type: local
        options:
          region: beijing
          zone: zone-a
          campus: campus-1
  nearby_match_level: campus

bind: 0.0.0.0
port: 53
namespace: default

resolvers:
  - name: dnsagent
    dns_ttl: 10
    enable: true
    suffix: "."
    option:
      route_labels: "env:prod"

  - name: meshproxy
    dns_ttl: 120
    enable: false
    option:
      reload_interval_sec: 30
      dns_answer_ip: 10.4.4.4
      recursion_available: true

recurse:
  enable: true
  timeoutSec: 1
  name_servers: []

mesh:
  mtls:
    enable: false
    ca_server: https://polaris-security.polaris-system.svc:8888
  metrics:
    enable: false
  ratelimit:
    enable: false
    network: unix
    address: /tmp/polaris-sidecar/ratelimit/rls.sock

debugger:
  enable: false
  port: 50000
```

字段说明：

| 配置 | 说明 |
| --- | --- |
| `polaris.addresses` | Polaris Server gRPC 地址列表 |
| `polaris.location` | 本机地域信息，用于就近路由 |
| `polaris.nearby_match_level` | 就近路由匹配级别 |
| `namespace` | 默认 Polaris Namespace |
| `resolvers[].name` | `dnsagent` 或 `meshproxy` |
| `resolvers[].enable` | 是否启用该解析器 |
| `resolvers[].dns_ttl` | 返回记录的 TTL |
| `resolvers[].suffix` | 参与解析的域名后缀 |
| `recurse.enable` | 未命中时是否递归查询上游 DNS |
| `recurse.timeoutSec` | 单次上游查询超时 |
| `recurse.name_servers` | 额外上游 DNS；端口固定使用 53 |
| `debugger.enable` | 是否开启调试 HTTP 服务 |

`debugger` 开启后会在监听地址上暴露调试接口。不要在公网或其他不可信网络暴露该端口。

## Mesh Beta 指南

> **Mesh 是实验性阶段的 Beta 功能，请勿用于生产环境。**

### 能力边界

`polaris-sidecar` 的 Mesh 部分主要提供：

- `meshproxy`：将 Polaris Service 映射到固定的 Mesh 虚拟 IP。
- mTLS Agent：通过 Unix Socket 为 Envoy 提供 SDS 证书。
- Metrics：从 Envoy Admin 读取调用指标并上报 Polaris。
- RLS：为 Envoy 提供 Rate Limit gRPC 服务。

它不包含完整的 Envoy 启动、iptables 入站/出站劫持、Pod 注入和 XDS 控制面。缺少这些组件时，应用流量不会因为启用 `meshproxy` 就自动经过 Envoy。

### 独立验证 `meshproxy`

仅在测试环境使用以下配置：

```yaml
resolvers:
  - name: dnsagent
    dns_ttl: 10
    enable: false
    suffix: "."
  - name: meshproxy
    dns_ttl: 120
    enable: true
    option:
      reload_interval_sec: 30
      dns_answer_ip: 10.4.4.4
      recursion_available: true
```

启动后查询：

```shell
dig @127.0.0.1 A demo.default +short
```

若 Polaris 中存在 `default/demo`，预期返回：

```text
10.4.4.4
```

该结果只说明 `meshproxy` 已生成虚拟 IP DNS 映射，**不代表业务流量已经经过 Envoy，也不代表 Mesh 链路可用**。

### mTLS

mTLS 默认关闭。测试环境可配置：

```yaml
mesh:
  mtls:
    enable: true
    ca_server: https://polaris-security.polaris-system.svc:8888
```

默认 SDS Unix Socket 为：

```text
/tmp/polaris-sidecar/mtls/sds.sock
```

Envoy 必须配置对应的 SDS Cluster 和证书引用。CA Server、Namespace、ServiceAccount、证书轮换和故障恢复均需在测试环境完成验证。

### Metrics

Metrics 默认关闭。启用后，Sidecar 从 Envoy Admin 的 `15000` 端口读取 Cluster 和调用统计，并将结果上报 Polaris：

```yaml
mesh:
  metrics:
    enable: true
```

该能力依赖 Envoy Admin 端口与 Sidecar 的部署约定。不要在不理解指标口径和上报频率的情况下用于生产容量评估。

### Rate Limit

Envoy RLS 默认关闭。Unix Socket 示例：

```yaml
mesh:
  ratelimit:
    enable: true
    network: unix
    address: /tmp/polaris-sidecar/ratelimit/rls.sock
```

默认地址为：

```text
/tmp/polaris-sidecar/ratelimit/rls.sock
```

Envoy 限流配置中的 domain、descriptor 和 Polaris 限流规则必须保持一致。该能力同样属于 Beta，请勿用于生产。

## 验证和排障

### 检查进程和端口

```shell
bash tool/p.sh
ss -lntup | grep ':53'
```

### 检查日志

```shell
tail -n 200 logs/polaris-sidecar.log
tail -n 200 logs/polaris-sidecar-error.log
```

重点确认：

- 配置是否成功解析。
- Sidecar 是否成功连接 Polaris。
- DNS Server 是否同时监听 UDP 和 TCP。
- 查询是否命中 `dnsagent`、`meshproxy` 或递归上游。

### 检查 Polaris 服务

在发起 DNS 查询前，先确认：

- Polaris 中确实存在对应 Namespace 和 Service。
- Service 下存在健康、未隔离且地址族匹配的实例。
- 路由标签对应的路由规则能够命中目标实例。
- 查询使用的 Service 名和 Namespace 与实际注册信息一致。

### 常见问题

| 现象 | 排查方向 |
| --- | --- |
| 启动时提示 `port should greater than 0` | 检查 `port` 或 `SIDECAR_PORT` |
| 启动时提示 `you should at least enable one resolver` | 至少启用 `dnsagent` 或 `meshproxy` |
| 无法监听 `53` 端口 | 检查端口占用、root 权限或 `CAP_NET_BIND_SERVICE` |
| Polaris 查询失败 | 检查 `polaris.addresses`、gRPC 端口、网络策略和鉴权 |
| A 查询没有结果，AAAA 查询有结果 | 实例可能只有 IPv6 地址，确认客户端地址族 |
| 本地服务可查询，外部域名失败 | 开启 `recurse.enable`，并确认保留可用上游 DNS |
| 搜索结果不符合预期 | 检查 Namespace 是否从域名最后一段正确推导 |
| 标签路由不生效 | 检查 `route_labels` 格式和 Polaris 路由规则 |
| `meshproxy` 返回 `10.4.4.4` 但应用不可用 | 检查 Envoy、XDS、iptables，以及 `10.4.4.4` 是否被正确路由 |
| mTLS 启动失败 | 检查 CA 地址、ServiceAccount、证书权限和 Unix Socket |
| RLS 无法连接 | 检查 Socket 路径、文件权限、Envoy Cluster 和 TLS 配置 |

### Mesh Beta 验证边界

以下结果都不能单独证明 Mesh 可用：

- Pod 中存在 `polaris-sidecar` 容器。
- Pod 中存在 Envoy 容器。
- `meshproxy` 能返回虚拟 IP。
- SDS 或 RLS Unix Socket 已经创建。

完整验证至少还需要确认 Envoy 配置已生效、业务流量确实经过 Envoy、目标 Cluster 可访问、mTLS 握手成功、指标口径正确，并完成异常和回滚测试。由于 Mesh 仍处于实验性 Beta 阶段，这些验证只用于测试环境。

## 安全建议

- 只允许可信网络访问 Polaris Server、DNS、Envoy Admin、调试端口和 Unix Socket。
- 不要将 Envoy Admin `15000` 端口暴露到 Pod 或宿主机外部。
- 不要在不可信环境中开启 `debugger`。
- DNS 查询日志可能包含业务域名，应按敏感运维数据管理。
- mTLS 私钥和证书只能通过受控 Unix Socket 提供给可信 Envoy。
- Mesh Beta 验证环境应与生产 Namespace、网络、证书和限流规则隔离。

## 升级与卸载

升级前：

- 备份 `polaris-sidecar.yaml` 和 `/etc/resolv.conf`。
- 对照目标版本发布说明检查配置字段。
- 在测试环境验证 DNS、递归、标签路由和 Mesh 组件。
- Mesh Beta 配置不得直接复制到生产。

虚拟机停止 Sidecar：

```shell
bash tool/stop.sh
```

卸载后还需要恢复 `/etc/resolv.conf`，移除不再需要的启动脚本、定时任务和日志目录。恢复 DNS 前应确保系统中仍有可用的上游 Nameserver。

## 代码对应关系

- 配置结构和默认值：`../internal/bootstrap/config/config.go`
- 配置校验：`../internal/bootstrap/config/verify.go`
- 环境变量定义：`../pkg/constants/env.go`
- DNS Handler 和递归降级：`../internal/resolver/handler.go`
- Local DNS 解析器：`../internal/resolver/dnsagent/plugin.go`
- Mesh DNS 解析器：`../internal/resolver/meshproxy/plugin.go`
- 递归 DNS 代理：`../internal/resolver/recursor/proxy.go`
- mTLS Agent：`../internal/mesh/mtls/agent.go`
- Metrics 上报：`../internal/mesh/metrics/server.go`
- Envoy RLS：`../internal/mesh/rls/server.go`
- 示例配置：`../polaris-sidecar.yaml`
- DNS 接入架构图源文件：`./image/dns-agent-architecture.dot`
- 开发指南：`./development.md`
