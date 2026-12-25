# go-mitmproxy

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](./LICENSE)
[![Go Version](https://img.shields.io/badge/go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![Release](https://img.shields.io/github/v/release/lqqyt2423/go-mitmproxy?display_name=tag&sort=semver)](https://github.com/lqqyt2423/go-mitmproxy/releases)

[English](./README.md)

`go-mitmproxy` 是一个用 Golang 实现的 [mitmproxy](https://mitmproxy.org/)，支持中间人攻击（Man-in-the-middle）并解析、监测、篡改 HTTP/HTTPS 流量。

## Fork 增强能力

本 fork（`github.com/zhaoboy9692/go-mitmproxy`）在原版 `lqqyt2423/go-mitmproxy` 基础上实际新增与强化了以下能力：

- **`CustomCA` 预置中间 CA 免安装拦截**：支持通过 `cert.NewCustomCA` 与 `proxy.Options.CustomCA` 加载已有 RSA 或 EC 中间 CA 及附加证书链 PEM（参考 [cmd/proxy_with_custom_ca/main.go](./cmd/proxy_with_custom_ca/main.go) 与 [examples/trusted-ca](./examples/trusted-ca)）。
- **`-boringfail` / `cert.BoringFailCA`（CVE-2026-114015 兼容模式）**：向客户端下发 `[畸形自签 P-256 叶子 + 目标站真实公网证书链]`（利用 `tls.Certificate.Leaf` 预解析机制让 Go 服务端直接完成 TLS 1.2/1.3 签名与发链），使未修补的 Apple `libboringssl` 设备（iOS `< 18.7.13 / 27.3.1`、老版本 macOS）无需安装或信任代理 CA 即可解密 HTTPS 流量；内置 `singleflight` 去重与 TTL 链缓存，支持 `http`/`https` CONNECT 与 `socks5` 上游代理且绝不绕过上游直连。
  - **限制说明**：开启后会破坏 Android、Linux、Windows 与已修补系统的证书校验（非老版本 Apple 设备调试场景请关闭）；不覆盖 HTTP/3（QUIC）；仅针对系统 TLS 栈。
- **`cert.SwitchableCA` 与 `Proxy` 运行时热切换**：`proxy.NewProxy` 会自动用 `*cert.SwitchableCA` 包装标准 `SelfSignCA` / `CustomCA` / `NewCaFunc`，支持通过 CLI `-boringfail`、`proxy.Options.BoringFail` 或 `(*proxy.Proxy).SetBoringFail(bool)` / `(*proxy.Proxy).BoringFailEnabled()` 原子热切换（下一次握手即时生效，`GetCertificate()` 始终返回标准根证书）。
- **其他历史 Fork 增强**：
  - **Server-Sent Events (SSE) 实时流式 Hook**：`Addon` 接口支持 `SSEStart`、`SSEMessage`、`SSEEnd` 实时事件回调；
  - **`InstanceLogAddon` 多实例文件日志**：`proxy.NewInstanceLogAddonWithFile`（及 CLI `-log_file` 参数）支持按实例输出结构化连接与请求日志；
  - **协议与稳定性改进**：WebSocket 请求头转发与 Hook 顺序修复、SOCKS5 拨号空指针修复、TLS 协商跳过 GREASE 值。

### 在 Go Module 中引入本 Fork

```go
// go.mod
replace github.com/lqqyt2423/go-mitmproxy => github.com/zhaoboy9692/go-mitmproxy latest
```

```go
p, err := proxy.NewProxy(&proxy.Options{
	Addr:       ":9080",
	BoringFail: true, // 或运行期调用 p.SetBoringFail(true/false) 热切换
})
```

## 主要功能

- 解析 HTTP/HTTPS 流量，可通过 [WEB 界面](#web-界面)查看流量详情。
- 支持[插件机制](#通过开发插件添加功能)，方便扩展自己需要的功能。多种事件 HOOK 可参考 [examples](./examples)。
- HTTPS 证书相关逻辑与 [mitmproxy](https://mitmproxy.org/) 兼容，并保存在 `~/.mitmproxy` 文件夹中。如果之前已经用过 `mitmproxy` 并安装信任了根证书，则 `go-mitmproxy` 可以直接使用。
- 支持 Map Remote 和 Map Local。
- 支持 HTTP/2
- 支持 WebSocket 协议解析。
- 支持 Server-Sent Events (SSE) 协议解析。
- 更多功能请参考[配置文档](#更多参数)。

## 暂未实现的功能

- 只支持客户端显示设置代理，不支持透明代理模式。

> 如需了解显示设置代理和透明代理模式的区别，请参考 Python 版本的 mitmproxy 文档：[How mitmproxy works](https://docs.mitmproxy.org/stable/concepts-howmitmproxyworks/)。`go-mitmproxy` 目前支持文中提到的『Explicit HTTP』和『Explicit HTTPS』。

## 命令行工具

### 安装

```bash
go install github.com/lqqyt2423/go-mitmproxy/cmd/go-mitmproxy@latest
```

### 使用

使用以下命令启动 go-mitmproxy 代理服务器：

```bash
go-mitmproxy
```

启动后，HTTP 代理地址默认为 9080 端口，Web 界面默认在 9081 端口。

首次启动后需安装证书以解析 HTTPS 流量，证书会在首次启动命令后自动生成，路径为 `~/.mitmproxy/mitmproxy-ca-cert.pem`。安装步骤可参考 Python mitmproxy 文档：[About Certificates](https://docs.mitmproxy.org/stable/concepts-certificates/)。

### 更多参数

可以使用以下命令查看 go-mitmproxy 的更多参数：

```bash
go-mitmproxy -h
```

```txt
Usage of go-mitmproxy:
  -addr string
    	proxy listen addr (default ":9080")
  -allow_hosts value
    	a list of allow hosts
  -boringfail
    	enable CVE-2026-114015 BoringFail mode (malformed leaf + genuine upstream chain for unpatched iOS/macOS)
  -cert_path string
    	path of generate cert files
  -debug int
    	debug mode: 1 - print debug log, 2 - show debug from
  -dump string
    	dump filename
  -dump_level int
    	dump level: 0 - header, 1 - header + body
  -f string
    	read config from the filename
  -ignore_hosts value
    	a list of ignore hosts
  -log_file string
    	log file path
  -map_local string
    	map local config filename
  -map_remote string
    	map remote config filename
  -proxyauth string
    	enable proxy authentication. Format: "username:pass", "user1:pass1|user2:pass2","any" to accept any user/pass combination
  -ssl_insecure
    	not verify upstream server SSL/TLS certificates.
  -upstream string
    	upstream proxy
  -upstream_cert
    	connect to upstream server to look up certificate details (default true)
  -version
    	show go-mitmproxy version
  -web_addr string
    	web interface listen addr (default ":9081")
```

## 作为包引入开发功能

### 简单示例

```golang
package main

import (
	"log"

	"github.com/lqqyt2423/go-mitmproxy/proxy"
)

func main() {
	opts := &proxy.Options{
		Addr:              ":9080",
		StreamLargeBodies: 1024 * 1024 * 5,
	}

	p, err := proxy.NewProxy(opts)
	if err != nil {
		log.Fatal(err)
	}

	log.Fatal(p.Start())
}
```

### 通过开发插件添加功能

参考示例 [examples](./examples)，可通过自己实现 `AddAddon` 方法添加自己实现的插件。

下面列出目前支持的事件节点：

```golang
type Addon interface {
	// 一个客户端已经连接到了mitmproxy。请注意，一个连接可能对应多个HTTP请求。
	ClientConnected(*ClientConn)

	// 一个客户端连接已关闭（由我们或客户端关闭）。
	ClientDisconnected(*ClientConn)

	// mitmproxy 已连接到服务器。
	ServerConnected(*ConnContext)

	// 服务器连接已关闭（由我们或服务器关闭）。
	ServerDisconnected(*ConnContext)

	// 与服务器的TLS握手已成功完成。
	TlsEstablishedServer(*ConnContext)

	// HTTP请求头已成功读取。此时，请求体为空。
	Requestheaders(*Flow)

	// 完整的HTTP请求已被读取。
	Request(*Flow)

	// HTTP响应头已成功读取。此时，响应体为空。
	Responseheaders(*Flow)

	// 完整的HTTP响应已被读取。
	Response(*Flow)

	// 流式请求体修改器
	StreamRequestModifier(*Flow, io.Reader) io.Reader

	// 流式响应体修改器
	StreamResponseModifier(*Flow, io.Reader) io.Reader

	// WebSocket 连接建立
	WebSocketStart(*Flow)

	// WebSocket 消息接收
	WebSocketMessage(*Flow)

	// WebSocket 连接关闭
	WebSocketEnd(*Flow)

	// SSE 连接建立
	SSEStart(*Flow)

	// SSE 消息接收
	SSEMessage(*Flow)

	// SSE 连接关闭
	SSEEnd(*Flow)

	// HTTP 请求失败
	RequestError(*Flow, error)

	// HTTP CONNECT 请求失败
	HTTPConnectError(*Flow, error)
}
```

## WEB 界面

你可以通过浏览器访问 http://localhost:9081/ 来使用 WEB 界面。

### 功能点

- 查看 HTTP/HTTPS 请求的详细信息
- 支持对 JSON 请求/响应进行格式化预览
- 支持二进制模式查看响应体
- 支持高级的筛选过滤规则
- 支持请求断点功能

### 截图示例

![](./assets/web-1.png)

![](./assets/web-2.png)

![](./assets/web-3.png)

## 赞助我

如果你觉得这个项目对你有帮助，不妨考虑给我买杯咖啡。如有技术问题，欢迎沟通。

如有商务合作、外包等需求，欢迎扫码添加微信好友交流。

<table>
  <thead>
    <tr>
      <th align="center" style="width: 240px;">
        <div>
          <img src="./assets/sponsor-me.jpeg" height="200px" alt="微信赞赏码"><br>
          <sub>微信赞赏码</sub>
        </div>
      </th>
      <th align="center" style="width: 240px;">
        <div>
          <img src="./assets/wx.jpg" height="200px" alt="联系我"><br>
          <sub>联系我</sub>
        </div>
      </th>
    </tr>
  </thead>
</table>

也欢迎使用 [Sqlman - MySQL GUI 数据库客户端](https://apps.apple.com/cn/app/sqlman-mysql-gui-%E6%95%B0%E6%8D%AE%E5%BA%93%E5%AE%A2%E6%88%B7%E7%AB%AF/id6498632117?mt=12)。

<div align="center" markdown="1">
   <a href="https://apps.apple.com/cn/app/sqlman-mysql-gui-%E6%95%B0%E6%8D%AE%E5%BA%93%E5%AE%A2%E6%88%B7%E7%AB%AF/id6498632117?mt=12">
     <img src="./assets/sqlman-cn.png" alt="sqlman" width="650"/>
   </a>
</div>

## License

[MIT License](./LICENSE)
