# go-mitmproxy

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](./LICENSE)
[![Go Version](https://img.shields.io/badge/go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![Release](https://img.shields.io/github/v/release/lqqyt2423/go-mitmproxy?display_name=tag&sort=semver)](https://github.com/lqqyt2423/go-mitmproxy/releases)

[简体中文](./README_CN.md)

`go-mitmproxy` is a Golang implementation of [mitmproxy](https://mitmproxy.org/) that supports man-in-the-middle attacks and parsing, monitoring, and tampering with HTTP/HTTPS traffic.

## Fork Enhancements

This fork (`github.com/zhaoboy9692/go-mitmproxy`) extends upstream `lqqyt2423/go-mitmproxy` with the following capabilities:

- **`CustomCA` Pre-Existing Intermediate CA Support**: Load an existing RSA or EC intermediate CA and optional chain PEM files via `cert.NewCustomCA` and `proxy.Options.CustomCA` for zero-config MITM (see [cmd/proxy_with_custom_ca/main.go](./cmd/proxy_with_custom_ca/main.go) and [examples/trusted-ca](./examples/trusted-ca)).
- **`-boringfail` / `cert.BoringFailCA` (CVE-2026-114015 Compatibility Mode)**: Sends `[validity-corrupted self-signed P-256 leaf + target's genuine public certificate chain]` using Go's `tls.Certificate.Leaf` pre-parsed hook so unpatched Apple `libboringssl` devices (iOS `< 18.7.13 / 27.3.1` and older macOS) can decrypt HTTPS traffic without installing or trusting a proxy root CA. Genuine upstream chains are fetched via `singleflight` + TTL cache and respect `http`/`https` CONNECT and `socks5` upstream proxies without bypassing them.
  - **Limitations**: Breaks TLS certificate verification on Android, Linux, Windows, and patched Apple systems (disable when not testing unpatched Apple devices); applies to TLS over TCP and does not affect HTTP/3 (QUIC); targets the system TLS stack only.
- **`cert.SwitchableCA` & Runtime Hot Toggle**: `proxy.NewProxy` automatically wraps standard `SelfSignCA` / `CustomCA` / `NewCaFunc` in `*cert.SwitchableCA`, enabling lock-free atomic switching via the `-boringfail` flag, `proxy.Options.BoringFail`, or `(*proxy.Proxy).SetBoringFail(bool)` / `(*proxy.Proxy).BoringFailEnabled()` (effective immediately on the next TLS handshake while `GetCertificate()` continues returning the standard root CA).
- **Additional Fork Improvements**:
  - **Server-Sent Events (SSE) Real-Time Streaming Hooks**: `Addon` callbacks `SSEStart`, `SSEMessage`, and `SSEEnd` for live SSE inspection.
  - **`InstanceLogAddon` Structured File Logging**: `proxy.NewInstanceLogAddonWithFile` (and CLI `-log_file`) for per-instance structured connection/request logs.
  - **Protocol & Stability Fixes**: WebSocket request header forwarding & hook ordering, SOCKS5 dial nil-dereference fix, and GREASE value skipping in TLS version negotiation.

### Using this Fork in Go Modules

```go
// go.mod
replace github.com/lqqyt2423/go-mitmproxy => github.com/zhaoboy9692/go-mitmproxy latest
```

```go
p, err := proxy.NewProxy(&proxy.Options{
	Addr:       ":9080",
	BoringFail: true, // or toggle dynamically via p.SetBoringFail(true/false)
})
```

## Key features

- Parses HTTP/HTTPS traffic and displays traffic details via a [web interface](#web-interface).
- Supports a [plugin mechanism](#adding-functionality-by-developing-plugins) for easily extending functionality. Various event hooks can be found in the [examples](./examples) directory.
- HTTPS certificate handling is compatible with [mitmproxy](https://mitmproxy.org/) and stored in the `~/.mitmproxy` folder. If the root certificate is already trusted from a previous use of `mitmproxy`, `go-mitmproxy` can use it directly.
- Map Remote and Map Local support.
- HTTP/2 support.
- WebSocket support.
- Server-Sent Events (SSE) support.
- Refer to the [configuration documentation](#additional-parameters) for more features.

## Unsupported features

- Only supports setting the proxy manually in the client, not transparent proxy mode.

> For more information on the difference between manually setting a proxy and transparent proxy mode, please refer to the mitmproxy documentation for the Python version: [How mitmproxy works](https://docs.mitmproxy.org/stable/concepts-howmitmproxyworks/). go-mitmproxy currently supports "Explicit HTTP" and "Explicit HTTPS" as mentioned in the article.

## Command Line Tool

### Installation

```bash
go install github.com/lqqyt2423/go-mitmproxy/cmd/go-mitmproxy@latest
```

### Usage

Use the following command to start the go-mitmproxy proxy server:

```bash
go-mitmproxy
```

After starting, the HTTP proxy address is set to port 9080 by default, and the web interface is set to port 9081 by default.

The certificate needs to be installed after the first startup to parse HTTPS traffic. The certificate will be automatically generated after the first startup command and stored in `~/.mitmproxy/mitmproxy-ca-cert.pem`. Installation steps can be found in the Python mitmproxy documentation: [About Certificates](https://docs.mitmproxy.org/stable/concepts-certificates/).

### Additional Parameters

You can use the following command to view more parameters of go-mitmproxy:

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

## Importing as a package for developing functionalities

### Simple Example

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

### Adding Functionality by Developing Plugins

Refer to the [examples](./examples) for adding your own plugins by implementing the `AddAddon` method.

The following are the currently supported event nodes:

```golang
type Addon interface {
	// A client has connected to mitmproxy. Note that a connection can correspond to multiple HTTP requests.
	ClientConnected(*ClientConn)

	// A client connection has been closed (either by us or the client).
	ClientDisconnected(*ClientConn)

	// Mitmproxy has connected to a server.
	ServerConnected(*ConnContext)

	// A server connection has been closed (either by us or the server).
	ServerDisconnected(*ConnContext)

	// The TLS handshake with the server has been completed successfully.
	TlsEstablishedServer(*ConnContext)

	// HTTP request headers were successfully read. At this point, the body is empty.
	Requestheaders(*Flow)

	// The full HTTP request has been read.
	Request(*Flow)

	// HTTP response headers were successfully read. At this point, the body is empty.
	Responseheaders(*Flow)

	// The full HTTP response has been read.
	Response(*Flow)

	// Stream request body modifier
	StreamRequestModifier(*Flow, io.Reader) io.Reader

	// Stream response body modifier
	StreamResponseModifier(*Flow, io.Reader) io.Reader

	// WebSocket connection established
	WebSocketStart(*Flow)

	// WebSocket message received
	WebSocketMessage(*Flow)

	// WebSocket connection closed
	WebSocketEnd(*Flow)

	// SSE connection established
	SSEStart(*Flow)

	// SSE message received
	SSEMessage(*Flow)

	// SSE connection closed
	SSEEnd(*Flow)

	// HTTP request failed with error
	RequestError(*Flow, error)

	// HTTP CONNECT request failed with error
	HTTPConnectError(*Flow, error)
}
```

## WEB Interface

You can access the web interface at http://localhost:9081/ using a web browser.

### Features

- View detailed information of HTTP/HTTPS requests
- Supports formatted preview of JSON requests/responses
- Supports binary mode to view response body
- Supports advanced filtering rules
- Supports request breakpoint function

### Screenshot Examples

![](./assets/web-1.png)

![](./assets/web-2.png)

![](./assets/web-3.png)

## Sponsor Me

If you find this project helpful, consider buying me a cup of coffee. Feel free to reach out for any technical inquiries.

For business cooperation, outsourcing projects, etc., feel free to scan the QR code to add me on WeChat for further discussion.

<table>
  <thead>
    <tr>
      <th align="center" style="width: 240px;">
        <div>
          <img src="./assets/sponsor-me.jpeg" height="200px" alt="WeChat QR Code for Sponsorship"><br>
          <sub>WeChat QR Code for Sponsorship</sub>
        </div>
      </th>
      <th align="center" style="width: 240px;">
        <div>
          <img src="./assets/wx.jpg" height="200px" alt="Contact Me"><br>
          <sub>Contact Me</sub>
        </div>
      </th>
    </tr>
  </thead>
</table>

Also welcome to try [Sqlman - MySQL Database GUI](https://apps.apple.com/us/app/sqlman-mysql-database-gui/id6498632117?mt=12).

<div align="center" markdown="1">
   <a href="https://apps.apple.com/us/app/sqlman-mysql-database-gui/id6498632117?mt=12">
	 <img src="./assets/sqlman-en.png" alt="sqlman" width="650"/>
   </a>
</div>

## License

[MIT License](./LICENSE)
