package proxy

import (
	"bytes"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// headerCaseRecorder 记录解密后的客户端连接上每个 HTTP/1 请求的
// header 原始大小写（key 小写 -> 线上原始写法）。
//
// net/http 解析请求时会用 textproto.CanonicalMIMEHeaderKey 把所有 header
// key 规范化（openid -> Openid、mpSource -> Mpsource）。代理随后用该 map
// 重建上游请求，上游收到的就是被改写过的名字。部分风控网关（如
// mapi.dianping.com）按原始 lowerCamelCase 名字取 header，查不到就 403。
//
// 记录器贴在 tls.Conn 下面，在 net/http 解析之前按 HTTP 报文帧结构增量扫描，
// 每解析完一个请求的 header 块就把它的原始写法入队；attacker 处理对应请求时
// 取队首恢复大小写。
type headerCaseRecorder struct {
	mu    sync.Mutex
	queue []map[string]string

	buf                 []byte
	state               recState
	cur                 map[string]string
	rem                 int
	recContentLength    int
	recTransferEncoding bool
}

type recState int

const (
	stRequestLine recState = iota
	stHeaders
	stBody
	stChunkSize
	stChunkData
	stChunkCRLF
	stTrailers
)

func newHeaderCaseRecorder() *headerCaseRecorder {
	return &headerCaseRecorder{state: stRequestLine}
}

func (r *headerCaseRecorder) feed(p []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, p...)
	r.process()
}

func (r *headerCaseRecorder) process() {
	for {
		switch r.state {
		case stRequestLine:
			idx := bytes.IndexByte(r.buf, '\n')
			if idx < 0 {
				return
			}
			line := bytes.TrimSuffix(r.buf[:idx], []byte{'\r'})
			r.buf = r.buf[idx+1:]
			if len(line) == 0 {
				continue
			}
			r.cur = make(map[string]string, 32)
			r.recContentLength = 0
			r.recTransferEncoding = false
			r.state = stHeaders
		case stHeaders:
			idx := bytes.IndexByte(r.buf, '\n')
			if idx < 0 {
				return
			}
			line := bytes.TrimSuffix(r.buf[:idx], []byte{'\r'})
			r.buf = r.buf[idx+1:]
			if len(line) == 0 {
				r.queue = append(r.queue, r.cur)
				r.cur = nil
				switch {
				case r.recTransferEncoding:
					r.state = stChunkSize
				case r.recContentLength > 0:
					r.rem = r.recContentLength
					r.state = stBody
				default:
					r.state = stRequestLine
				}
				continue
			}
			colon := bytes.IndexByte(line, ':')
			if colon > 0 {
				name := strings.TrimSpace(string(line[:colon]))
				lname := strings.ToLower(name)
				if name != "" {
					r.cur[lname] = name
				}
				if lname == "content-length" {
					v := strings.TrimSpace(string(line[colon+1:]))
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						r.recContentLength = n
					}
				} else if lname == "transfer-encoding" {
					v := strings.ToLower(string(line[colon+1:]))
					if strings.Contains(v, "chunked") {
						r.recTransferEncoding = true
					}
				}
			}
		case stBody:
			if len(r.buf) == 0 {
				return
			}
			n := len(r.buf)
			if n > r.rem {
				n = r.rem
			}
			r.buf = r.buf[n:]
			r.rem -= n
			if r.rem == 0 {
				r.state = stRequestLine
			}
		case stChunkSize:
			idx := bytes.IndexByte(r.buf, '\n')
			if idx < 0 {
				return
			}
			line := strings.TrimSpace(string(bytes.TrimSuffix(r.buf[:idx], []byte{'\r'})))
			r.buf = r.buf[idx+1:]
			if i := strings.IndexByte(line, ';'); i >= 0 {
				line = line[:i]
			}
			n, err := strconv.ParseInt(strings.TrimSpace(line), 16, 64)
			if err != nil || n < 0 {
				r.state = stRequestLine
				r.buf = nil
				return
			}
			if n == 0 {
				r.state = stTrailers
				continue
			}
			r.rem = int(n)
			r.state = stChunkData
		case stChunkData:
			if len(r.buf) == 0 {
				return
			}
			n := len(r.buf)
			if n > r.rem {
				n = r.rem
			}
			r.buf = r.buf[n:]
			r.rem -= n
			if r.rem == 0 {
				r.state = stChunkCRLF
			}
		case stChunkCRLF:
			if len(r.buf) < 2 {
				return
			}
			r.buf = r.buf[2:]
			r.state = stChunkSize
		case stTrailers:
			idx := bytes.IndexByte(r.buf, '\n')
			if idx < 0 {
				return
			}
			line := bytes.TrimSpace(r.buf[:idx])
			r.buf = r.buf[idx+1:]
			if len(line) == 0 {
				r.state = stRequestLine
			}
		}
	}
}

// Next 取下一个请求的 header 原始大小写映射。
func (r *headerCaseRecorder) Next() map[string]string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.queue) == 0 {
		return nil
	}
	m := r.queue[0]
	r.queue = r.queue[1:]
	return m
}

// restoreHeaderCase 把 h 的 key 改回 orig 记录的原始写法。
func restoreHeaderCase(h http.Header, orig map[string]string) {
	if len(orig) == 0 || len(h) == 0 {
		return
	}
	out := make(http.Header, len(h))
	for k, v := range h {
		if raw, ok := orig[strings.ToLower(k)]; ok && raw != "" {
			out[raw] = v
			continue
		}
		out[k] = v
	}
	for k := range h {
		delete(h, k)
	}
	for k, v := range out {
		h[k] = v
	}
}

// recordingConn 在 net/http 解析之前截获明文 HTTP 字节。
type recordingConn struct {
	net.Conn
	rec *headerCaseRecorder
}

func (c *recordingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.rec.feed(p[:n])
	}
	return n, err
}
