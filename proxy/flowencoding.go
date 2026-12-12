package proxy

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	log "github.com/sirupsen/logrus"
)

var errEncodingNotSupport = errors.New("content-encoding not support")

var textContentTypes = []string{
	"text",
	"javascript",
	"json",
}

func (r *Response) IsTextContentType() bool {
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		return false
	}
	for _, substr := range textContentTypes {
		if strings.Contains(contentType, substr) {
			return true
		}
	}
	return false
}

func (req *Request) DecodedBody() ([]byte, error) {
	if len(req.Body) == 0 {
		return req.Body, nil
	}

	enc := req.Header.Get("Content-Encoding")
	if enc == "" || strings.EqualFold(strings.TrimSpace(enc), "identity") {
		return req.Body, nil
	}

	decodedBody, decodedErr := decode(enc, req.Body)
	if decodedErr != nil {
		log.Error(decodedErr)
		return nil, decodedErr
	}

	return decodedBody, nil
}

func (r *Response) DecodedBody() ([]byte, error) {
	if len(r.Body) == 0 {
		return r.Body, nil
	}

	enc := r.Header.Get("Content-Encoding")
	if enc == "" || strings.EqualFold(strings.TrimSpace(enc), "identity") {
		return r.Body, nil
	}

	decodedBody, decodedErr := decode(enc, r.Body)
	if decodedErr != nil {
		log.Error(decodedErr)
		return nil, decodedErr
	}

	return decodedBody, nil
}

func (r *Response) ReplaceToDecodedBody() {
	body, err := r.DecodedBody()
	if err != nil {
		return
	}

	r.Body = body
	r.Header.Del("Content-Encoding")
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	r.Header.Del("Transfer-Encoding")
}

func decode(enc string, body []byte) ([]byte, error) {
	// Content codings are case-insensitive, and x-gzip is an alias of gzip (RFC 9110 8.4.1)
	enc = strings.ToLower(strings.TrimSpace(enc))
	if enc == "gzip" || enc == "x-gzip" {
		dreader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		buf := bytes.NewBuffer(make([]byte, 0))
		_, err = io.Copy(buf, dreader)
		if err != nil {
			return nil, err
		}
		err = dreader.Close()
		if err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	} else if enc == "br" {
		dreader := brotli.NewReader(bytes.NewReader(body))
		buf := bytes.NewBuffer(make([]byte, 0))
		_, err := io.Copy(buf, dreader)
		if err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	} else if enc == "deflate" {
		// "deflate" is zlib-wrapped (RFC 9110), but some servers send raw DEFLATE
		if zreader, err := zlib.NewReader(bytes.NewReader(body)); err == nil {
			buf := bytes.NewBuffer(make([]byte, 0))
			if _, err = io.Copy(buf, zreader); err == nil {
				return buf.Bytes(), nil
			}
		}
		dreader := flate.NewReader(bytes.NewReader(body))
		buf := bytes.NewBuffer(make([]byte, 0))
		_, err := io.Copy(buf, dreader)
		if err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	} else if enc == "zstd" {
		dreader, err := zstd.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		buf := bytes.NewBuffer(make([]byte, 0))
		_, err = io.Copy(buf, dreader)
		if err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}

	return nil, errEncodingNotSupport
}
