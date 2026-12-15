package proxy

import (
	"bufio"
	"bytes"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

// sseReader wraps an io.Reader to parse SSE events and trigger hooks
type sseReader struct {
	flow   *Flow
	proxy  *Proxy
	reader *bufio.Reader
	// line holds the current line, without its line ending. lines holds the
	// lines of the current event. Together they are all that is kept of the
	// stream, so each byte is examined once.
	line  []byte
	lines []string
	// skipLF is set when the last line ended with CR, so that an LF at the
	// start of the next read is taken as part of that CRLF.
	skipLF  bool
	started bool
	ended   bool
	mu      sync.Mutex
}

// newSSEReader creates a new SSE reader wrapper
func newSSEReader(f *Flow, r io.Reader) io.Reader {
	return &sseReader{
		flow:   f,
		proxy:  f.ConnContext.proxy,
		reader: bufio.NewReader(r),
	}
}

// Read implements io.Reader, parsing SSE events as data is read
func (sr *sseReader) Read(p []byte) (n int, err error) {
	sr.mu.Lock()
	defer sr.mu.Unlock()

	if sr.ended {
		return 0, io.EOF
	}

	// 从底层 reader 读取数据
	n, err = sr.reader.Read(p)
	if n > 0 {
		sr.parseEvents(p[:n])
	}

	if err != nil {
		// 流结束，触发 SSEEnd
		if sr.started {
			sr.flushEvent() // 处理最后一个可能不完整的事件
			sr.triggerEnd()
		}
		return n, err
	}

	if !sr.started {
		sr.started = true
	}

	return n, nil
}

// parseEvents splits data into lines and reports each event when the blank
// line that ends it arrives. Lines may end with LF, CRLF or CR, as the SSE
// format allows.
func (sr *sseReader) parseEvents(data []byte) {
	for len(data) > 0 {
		if sr.skipLF {
			sr.skipLF = false
			if data[0] == '\n' {
				data = data[1:]
				continue
			}
		}
		i := bytes.IndexAny(data, "\r\n")
		if i < 0 {
			sr.line = append(sr.line, data...)
			return
		}
		sr.line = append(sr.line, data[:i]...)
		sr.skipLF = data[i] == '\r'
		data = data[i+1:]
		sr.endLine()
	}
}

// endLine adds the current line to the current event, or, if the line is
// blank, reports the event.
func (sr *sseReader) endLine() {
	if len(sr.line) == 0 {
		sr.dispatchEvent()
		return
	}
	sr.lines = append(sr.lines, string(sr.line))
	sr.line = sr.line[:0]
}

// dispatchEvent parses the current event's lines and, if the event has data,
// records it and runs the SSEMessage hooks.
func (sr *sseReader) dispatchEvent() {
	if len(sr.lines) == 0 {
		return
	}
	event := sr.parseEvent(strings.Join(sr.lines, "\n"))
	sr.lines = sr.lines[:0]

	// 只处理有 data 字段的事件
	if event.Data != "" {
		// 保存到 Flow 中
		sr.flow.SSE.addEvent(event)

		// 触发 SSEMessage hook（通过 f.SSE.Events 访问最新事件）
		for _, addon := range sr.proxy.Addons {
			addon.SSEMessage(sr.flow)
		}
	}
}

// flushEvent reports an event that the stream ended without a blank line.
func (sr *sseReader) flushEvent() {
	if len(sr.line) > 0 {
		sr.lines = append(sr.lines, string(sr.line))
		sr.line = sr.line[:0]
	}
	sr.dispatchEvent()
}

// parseEvent 解析 SSE 事件文本
func (sr *sseReader) parseEvent(text string) *SSEEvent {
	event := &SSEEvent{
		Event: "message",
		Data:  "",
		Raw:   text,
		Time:  time.Now(),
	}

	// 按行解析
	lines := strings.Split(text, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		// 跳过注释行
		if strings.HasPrefix(line, ":") {
			continue
		}

		// 解析 field: value 格式
		if idx := strings.Index(line, ":"); idx != -1 {
			field := strings.TrimSpace(line[:idx])
			value := strings.TrimSpace(line[idx+1:])

			switch field {
			case "data":
				// 多个 data 行用换行符连接
				if event.Data != "" {
					event.Data += "\n"
				}
				event.Data += value
			case "event":
				event.Event = value
			case "id":
				event.ID = value
			case "retry":
				if retry, err := strconv.Atoi(value); err == nil {
					event.Retry = retry
				}
			}
		}
	}

	return event
}

// triggerEnd 触发 SSE 结束 hook
func (sr *sseReader) triggerEnd() {
	if sr.ended {
		return
	}

	sr.ended = true

	for _, addon := range sr.proxy.Addons {
		addon.SSEEnd(sr.flow)
	}

	log.Debugf("SSE stream ended for %s", sr.flow.Request.URL.String())
}
