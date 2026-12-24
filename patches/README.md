# Xray-core 兼容版

基础依赖为 [XTLS/Xray-core v26.3.27](https://github.com/XTLS/Xray-core/tree/v26.3.27)，Go 模块版本为 `v1.260327.0`。内核补丁按原项目 MPL-2.0 许可提供。本分支保留基础版本的 REALITY 握手、VLESS 账号格式、Vision flow 和 XUDP 约定。它不会自动引入上游此后的其他变化。

## 补丁来源

| 范围 | XTLS/Xray-core 上游 | 本地处理 |
| --- | --- | --- |
| Vision 分段 | [#7452](https://github.com/XTLS/Xray-core/pull/7452) | 跨多次写入跟踪 TLS 记录边界，完整写出填充内容后再切换到直传。 |
| 连接结束 | [#6834](https://github.com/XTLS/Xray-core/pull/6834) | 进入直传后关闭底层连接，避免把外层 `close_notify` 送入内层 TLS。普通 TLS 仍正常发送关闭通知。 |
| 服务端 Mux | [5745dea](https://github.com/XTLS/Xray-core/commit/5745dea)、[#7359](https://github.com/XTLS/Xray-core/pull/7359) | 多个子流共用串行写入器，保持原帧格式和发送时机。 |
| Linux Splice | [#7637](https://github.com/XTLS/Xray-core/pull/7637) | 参考上游的分段计数方式，增加可变限速策略检查与低流量连接的读超时处理。默认关闭。 |
| 监听恢复 | 本地实现 | 核心报告 TCP 接收循环和 UDP 读取循环是否已退出。初始化失败会清理已创建的资源。 |
| TLS | [#7544](https://github.com/XTLS/Xray-core/pull/7544) | 跨多次 TCP 读取的 ClientHello 等待后续数据，受原嗅探超时约束。未加入自定义 TLS 分片协议。 |
| HTTP | [#7609](https://github.com/XTLS/Xray-core/pull/7609) | 在请求头结束处停止解析，避免将正文识别为 Host。 |
| QUIC | [#6695](https://github.com/XTLS/Xray-core/pull/6695)、[#6882](https://github.com/XTLS/Xray-core/pull/6882)、[#7292](https://github.com/XTLS/Xray-core/pull/7292) | 识别 QUIC v2、容忍尾部填充，拒绝缺失数据造成的空主机名。 |
| 缓冲区 | [#6723](https://github.com/XTLS/Xray-core/pull/6723)、[#6743](https://github.com/XTLS/Xray-core/pull/6743)、[#7649](https://github.com/XTLS/Xray-core/pull/7649) | 部分写入后继续，区分可重试与终止性读取错误。 |
| 账号撤销 | [#7545](https://github.com/XTLS/Xray-core/pull/7545) | 按 26.3.27 的接口适配 VLESS，撤销注册时取消会话并关闭连接。Vision 直传时关闭底层连接，避免向内层 TLS 写入外层关闭通知。其他受管理的协议由本项目调度器跟踪转发中的连接。 |

嗅探代码和对应上游测试对照 [v26.12.22](https://github.com/XTLS/Xray-core/tree/cb0b20ee851d7fd68a903756b0c6ae3cd6486349)。`scripts/go-compat.sh` 在临时目录应用补丁，通过独立的 modfile 引用该副本，结束后清理。构建同一目标时请串行执行。更新基础版前先检查这些修复是否已包含，再调整脚本中的版本约束并重新验证。

## 热更新与可选功能

- `NewV2board` 接受数字或十进制字符串形式的端口和 `xver`。使用面板 REALITY 配置时，`dest` 为空沿用 `server_name`，目标自带端口优先，否则取 `tls_settings.server_port`，缺省用 443。支持裸 IPv6、带方括号的 IPv6 和 `[IPv6]:端口`。端口范围为 1 至 65535，`xver` 取 0、1、2，缺省用 0。继续使用本地 REALITY 目标的节点不需要填写面板目标。
- 先构建候选入站、出站和账号。换到无重叠的新端口时先启动新监听，失败则保留原监听。同端口需要释放端口再绑定，期间已有会话可能断开。启动失败会尝试恢复上一份成功配置和最近的用户列表。原端口若被占用，下轮继续尝试。
- 每次节点刷新前核对受管理的入站和出站，检查可报告状态的 TCP、UDP 循环。即便面板离线或返回 304，进程仍能使用内存中的配置恢复已退出的监听。此检查无法判断公网链路、目标站或防火墙状态。进程重启后仍需从面板加载。
- 无需修改原配置。需要试用时在单个节点已有的 `ControllerConfig` 下加入相应选项，单独观察效果。

```yaml
ControllerConfig:
  SniffingRouteOnly: false
  EnableSplice: false
```

`SniffingRouteOnly` 打开后，识别到的域名用于路由与审计，实际连接保留客户端指定的目标。FakeDNS 仍按原有逻辑还原地址。`DisableSniffing` 仍然优先。依赖服务端通过域名重新解析目标 IP 的节点请保持默认值。

`EnableSplice` 只允许符合条件的 Linux VLESS Vision TCP 直传下行尝试内核转发。要求用户流量计数可用，节点与用户当前均不限速，且未启用自动限速。Mux、UDP、其他协议和未应用兼容补丁的程序继续走普通转发。每段最多 1 MiB，读取等待上限 1 秒，按已传输字节更新计数。运行中新增限速后，在下一段开始前退回限速写入器。正在传输的这一段可能在限速变更后完成，写入阻塞也会影响更新时间。严格要求即时限速的节点保持默认值。建议先用 Linux 测试节点核对计费、限速和吞吐。

## 本地检查

以下命令只运行本地测试，避开历史测试中的真实面板和证书服务调用。

```sh
sh scripts/go-compat.sh test -run '^$' ./...
sh scripts/go-compat.sh test github.com/xtls/xray-core/common/protocol/quic github.com/xtls/xray-core/common/protocol/http github.com/xtls/xray-core/common/protocol/tls github.com/xtls/xray-core/common/buf github.com/xtls/xray-core/proxy/vless
sh scripts/go-compat.sh test -race -run '^Test(Reload|Splice|OuterClosure|VisionWriter|TlsRecordEnd|SimultaneousMuxReply|Panel|AliveSnapshot|DeviceWindow|SessionRemoval|RateWait|AuditQueue|Traffic|CompareUserList|ConcurrentLinkCounters|CertificateLookup|QUICSniff|Build|StatsWriter|Compat)' ./api/newV2board ./app/mydispatcher ./common/limiter ./common/rule ./service/controller ./common/mylego github.com/xtls/xray-core/proxy github.com/xtls/xray-core/common/mux github.com/xtls/xray-core/common/buf github.com/xtls/xray-core/common/protocol/tls github.com/xtls/xray-core/proxy/vless
sh scripts/go-compat.sh test -run '^$' -bench CompareUserList -benchmem -count 3 ./service/controller
```

## NewV2board 上报和升级顺序

1. 先更新面板 `app/Http/Controllers/V1/Server/UniProxyController.php`。让反向代理转发 `X-Report-ID`，多实例共用支持原子锁的缓存，建议 Redis。旧节点不带批次号仍可上报。沿用现有访问日志表，不需要新增数据库结构。
2. 确保所有面板实例已加载新代码，再升级节点。`push` 和 `visit` 均应返回 HTTP 200 和 `{"data":true}`。未升级面板时，响应丢失后的重试有重复入账风险。
3. 先观察少量节点的流量和拒绝记录。批次确认在面板缓存保留 24 小时，作用于同节点、同接口、同 ID 和相同内容。缓存失效、任务部分投递或进程异常退出仍可能造成重复或丢失。确认表示接口已接收，异步计费是否完成还需核对面板任务队列。
4. 节点待确认数据保留在内存。每个节点控制器最多积压 16,384 条审计事件，每批最多 2,000 条。队列满时保留已有记录、丢弃新增事件并汇总告警。上报项仅包含被规则拒绝的请求，使用面板规则 ID、本地命中内容、用户 ID、目标、来源 IP 和时间。本地规则不填面板 ID。保留现有正则匹配语义和日志访问权限。
