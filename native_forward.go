//go:build s2plugin

package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

const (
	nativeMaxBodyBytes   int64 = 64 << 20
	nativeMaxFrameBytes        = 1 << 20
	nativeResponseChunk        = 32 << 10
	nativeProxyPoolLimit       = 32
)

var (
	nativeInvalidRequest = &nativeForwardError{"PLUGIN_INVALID_REQUEST", "Invalid plugin request metadata or framing"}
	nativeInvalidTarget  = &nativeForwardError{"PLUGIN_UNSUPPORTED_TARGET", "Unsupported OpenAI OAuth request destination"}
	nativeInvalidProxy   = &nativeForwardError{"PLUGIN_INVALID_PROXY", "Invalid account proxy configuration"}
	nativeBodyTooLarge   = &nativeForwardError{"PLUGIN_REQUEST_TOO_LARGE", "Plugin request body exceeds the limit"}
	nativeUpstreamFailed = &nativeForwardError{"PLUGIN_UPSTREAM_FAILED", "OpenAI upstream request failed"}
	nativeResponseFailed = &nativeForwardError{"PLUGIN_RESPONSE_READ_FAILED", "OpenAI upstream response interrupted"}
	nativeForwardPool    = &nativeTransportPool{byProxy: make(map[string]nativePoolEntry)}
)

type nativeForwardError struct{ code, message string }

func (e *nativeForwardError) Error() string { return e.message }

type nativeForwardStream interface {
	Context() context.Context
	Recv() (*pluginv1.ForwardRequest, error)
	Send(*pluginv1.ForwardResponse) error
}

func (p *nativePlugin) Forward(stream pluginv1.TransportPlugin_ForwardServer) error {
	return nativeForward(stream, nativeForwardPool.transport)
}

func nativeForward(stream nativeForwardStream, transport func(*url.URL) http.RoundTripper) error {
	started := time.Now()
	ctx := stream.Context()
	first, err := stream.Recv()
	if err != nil {
		return sendNativeForwardError(stream, nativeInvalidRequest, false)
	}
	start := first.GetStart()
	if start == nil || start.GetPlatform() != "openai" || start.GetAccountType() != "oauth" || start.GetMethod() != http.MethodPost {
		return sendNativeForwardError(stream, nativeInvalidRequest, false)
	}
	target, err := nativeTargetURL(start.GetUrl(), start.GetHost())
	if err != nil {
		return sendNativeForwardError(stream, nativeInvalidTarget, false)
	}
	proxy, err := nativeProxyURL(start.GetProxyUrl())
	if err != nil {
		return sendNativeForwardError(stream, nativeInvalidProxy, false)
	}
	headers, length, failure := nativeRequestHeaders(start, target)
	if failure != nil {
		return sendNativeForwardError(stream, failure, false)
	}
	var body io.ReadCloser = http.NoBody
	if start.GetHasBody() {
		body = &nativeRequestBody{stream: stream, expected: length}
	} else {
		end, err := stream.Recv()
		if err != nil || !end.GetBodyEnd() {
			return sendNativeForwardError(stream, nativeInvalidRequest, false)
		}
	}

	request := &http.Request{
		Method: start.GetMethod(), URL: target, Host: target.Host,
		Header: headers, Body: body, ContentLength: length,
	}
	if start.GetHost() != "" {
		request.Host = start.GetHost()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// RoundTrip returns redirects directly. The host decides how to use the response.
	response, err := transport(proxy).RoundTrip(request.WithContext(ctx))
	if err != nil {
		var requestFailure *nativeForwardError
		if errors.As(err, &requestFailure) {
			return sendNativeForwardError(stream, requestFailure, true)
		}
		return sendNativeForwardError(stream, nativeUpstreamFailed, true)
	}
	defer response.Body.Close()
	return streamNativeResponse(stream, response, started)
}

func nativeTargetURL(raw, host string) (*url.URL, error) {
	target, err := url.Parse(raw)
	if err != nil || target.Scheme != "https" || target.Host == "" || target.User != nil || target.Opaque != "" ||
		target.Fragment != "" || strings.Contains(raw, "#") || target.EscapedPath() != target.Path ||
		!nativeHTTPSHost(target.Host, target.Hostname()) {
		return nil, nativeInvalidTarget
	}
	if host != "" && !nativeHTTPSHost(host, target.Hostname()) {
		return nil, nativeInvalidTarget
	}
	switch strings.ToLower(target.Hostname()) {
	case "chatgpt.com":
		if nativeCodexPath(target.Path) {
			return target, nil
		}
	case "api.openai.com":
		// The host uses this platform URL for its OpenAI count-tokens request.
		if target.Path == "/v1/responses/input_tokens" {
			return target, nil
		}
	}
	return nil, nativeInvalidTarget
}

func nativeHTTPSHost(authority, hostname string) bool {
	return strings.EqualFold(authority, hostname) || strings.EqualFold(authority, hostname+":443")
}

func nativeCodexPath(path string) bool {
	switch path {
	case "/backend-api/codex/responses", "/backend-api/codex/realtime/calls", "/backend-api/codex/alpha/search", "/backend-api/codex/images/generations", "/backend-api/codex/images/edits":
		return true
	}
	const prefix = "/backend-api/codex/responses/"
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	suffix := strings.Split(strings.TrimPrefix(path, prefix), "/")
	if len(suffix) > 8 {
		return false
	}
	for _, segment := range suffix {
		if len(segment) == 0 || len(segment) > 128 || strings.Trim(segment, ".") == "" || strings.IndexFunc(segment, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.", r))
		}) >= 0 {
			return false
		}
	}
	return true
}

func nativeProxyURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	proxy, err := url.Parse(raw)
	if err != nil || proxy.Hostname() == "" || proxy.Opaque != "" || (proxy.Path != "" && proxy.Path != "/") ||
		proxy.RawPath != "" || proxy.RawQuery != "" || proxy.ForceQuery || proxy.Fragment != "" || strings.Contains(raw, "#") {
		return nil, nativeInvalidProxy
	}
	switch proxy.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, nativeInvalidProxy
	}
	if port := proxy.Port(); port != "" || strings.HasSuffix(proxy.Host, ":") {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || value == 0 {
			return nil, nativeInvalidProxy
		}
	} else if proxy.Scheme == "socks5" || proxy.Scheme == "socks5h" {
		// The standard transport sends SOCKS hostnames to the proxy for DNS resolution.
		proxy.Host += ":1080"
	}
	return proxy, nil
}

func nativeRequestHeaders(start *pluginv1.ForwardRequestStart, target *url.URL) (http.Header, int64, *nativeForwardError) {
	headers := make(http.Header, len(start.GetHeaders()))
	for key, header := range start.GetHeaders() {
		if !nativeHeaderNameValid(key) {
			return nil, 0, nativeInvalidRequest
		}
		for _, value := range header.GetValues() {
			if strings.IndexFunc(value, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) >= 0 {
				return nil, 0, nativeInvalidRequest
			}
			headers.Add(key, value)
		}
	}
	if values := headers.Values("Host"); len(values) != 0 {
		if len(values) != 1 || !nativeHTTPSHost(values[0], target.Hostname()) {
			return nil, 0, nativeInvalidTarget
		}
		headers.Del("Host")
	}
	length := start.GetContentLength()
	if length < -1 || (!start.GetHasBody() && length > 0) {
		return nil, 0, nativeInvalidRequest
	}
	if values := headers.Values("Content-Length"); len(values) != 0 {
		if len(values) != 1 {
			return nil, 0, nativeInvalidRequest
		}
		declared, err := strconv.ParseInt(strings.TrimSpace(values[0]), 10, 64)
		if err != nil || declared < 0 || (length > 0 && declared != length) || (!start.GetHasBody() && declared != 0) ||
			(start.GetHasBody() && declared == 0) {
			return nil, 0, nativeInvalidRequest
		}
		length = declared
		headers.Del("Content-Length") // The HTTP transport serializes the validated length.
	}
	if length > nativeMaxBodyBytes {
		return nil, 0, nativeBodyTooLarge
	}
	if !start.GetHasBody() {
		length = 0
	} else if length == 0 {
		length = -1 // Go represents a non-nil body of unknown length as zero or -1.
	}
	stripNativeHopHeaders(headers)
	if _, exists := headers["User-Agent"]; !exists {
		headers["User-Agent"] = nil // Suppress the HTTP transport's synthesized User-Agent.
	}
	return headers, length, nil
}

func nativeHeaderNameValid(name string) bool {
	return name != "" && strings.IndexFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", r))
	}) < 0
}

func stripNativeHopHeaders(headers http.Header) {
	for _, value := range headers.Values("Connection") {
		for _, token := range strings.Split(value, ",") {
			headers.Del(strings.TrimSpace(token))
		}
	}
	for _, key := range []string{"Connection", "Keep-Alive", "Proxy-Connection", "Proxy-Authenticate", "Proxy-Authorization", "TE", "Trailer", "Transfer-Encoding", "Upgrade"} {
		headers.Del(key)
	}
}

type nativeRequestBody struct {
	stream   nativeForwardStream
	pending  []byte
	expected int64
	received int64
	done     bool
}

func (b *nativeRequestBody) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	if len(b.pending) == 0 {
		if b.done {
			return 0, io.EOF
		}
		frame, err := b.stream.Recv()
		if err != nil {
			return 0, nativeInvalidRequest
		}
		if frame.GetBodyEnd() {
			b.done = true
			if b.expected >= 0 && b.received != b.expected {
				return 0, nativeInvalidRequest
			}
			return 0, io.EOF
		}
		chunk := frame.GetBodyChunk()
		if len(chunk) == 0 {
			return 0, nativeInvalidRequest
		}
		if len(chunk) > nativeMaxFrameBytes || int64(len(chunk)) > nativeMaxBodyBytes-b.received {
			return 0, nativeBodyTooLarge
		}
		if b.expected >= 0 && int64(len(chunk)) > b.expected-b.received {
			return 0, nativeInvalidRequest
		}
		b.received += int64(len(chunk))
		b.pending = chunk
	}
	n := copy(dst, b.pending)
	b.pending = b.pending[n:]
	return n, nil
}

func (*nativeRequestBody) Close() error { return nil }

func streamNativeResponse(stream nativeForwardStream, response *http.Response, started time.Time) error {
	headers := response.Header.Clone()
	stripNativeHopHeaders(headers)
	converted := make(map[string]*pluginv1.HeaderValues, len(headers))
	for key, values := range headers {
		converted[key] = &pluginv1.HeaderValues{Values: append([]string(nil), values...)}
	}
	if err := stream.Send(&pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_Start{Start: &pluginv1.ForwardResponseStart{
		StatusCode: int32(response.StatusCode), Status: response.Status, Protocol: response.Proto,
		ProtocolMajor: int32(response.ProtoMajor), ProtocolMinor: int32(response.ProtoMinor),
		Headers: converted, ContentLength: response.ContentLength,
	}}}); err != nil {
		return err
	}
	buffer := make([]byte, nativeResponseChunk)
	var total int64
	for {
		if err := stream.Context().Err(); err != nil {
			return err
		}
		n, err := response.Body.Read(buffer)
		if n > 0 {
			total += int64(n)
			if sendErr := stream.Send(&pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_BodyChunk{BodyChunk: append([]byte(nil), buffer[:n]...)}}); sendErr != nil {
				return sendErr
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return sendNativeForwardError(stream, nativeResponseFailed, true)
		}
	}
	return stream.Send(&pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_End{End: &pluginv1.ForwardResponseEnd{
		BytesReceived: total, DurationMs: time.Since(started).Milliseconds(),
	}}})
}

func sendNativeForwardError(stream nativeForwardStream, failure *nativeForwardError, sent bool) error {
	if err := stream.Context().Err(); err != nil {
		return err
	}
	return stream.Send(&pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_Error{Error: &pluginv1.ForwardResponseError{
		Code: failure.code, Message: failure.message, RequestSent: sent,
	}}})
}

type nativePoolEntry struct {
	used      uint64
	transport *http.Transport
}

type nativeTransportPool struct {
	mu      sync.Mutex
	counter uint64
	byProxy map[string]nativePoolEntry
}

func (p *nativeTransportPool) transport(proxy *url.URL) http.RoundTripper {
	key := ""
	if proxy != nil {
		key = proxy.String()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.counter++
	if entry, found := p.byProxy[key]; found {
		entry.used = p.counter
		p.byProxy[key] = entry
		return entry.transport
	}
	if len(p.byProxy) >= nativeProxyPoolLimit {
		var oldest string
		var oldestEntry nativePoolEntry
		for key, entry := range p.byProxy {
			if oldestEntry.transport == nil || entry.used < oldestEntry.used {
				oldest, oldestEntry = key, entry
			}
		}
		delete(p.byProxy, oldest)
		oldestEntry.transport.CloseIdleConnections()
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil // The account proxy is the only proxy source.
	if proxy != nil {
		transport.Proxy = http.ProxyURL(proxy)
	}
	transport.DisableCompression = true
	transport.MaxIdleConns = 32
	transport.MaxIdleConnsPerHost = 8
	transport.MaxResponseHeaderBytes = 1 << 20
	p.byProxy[key] = nativePoolEntry{used: p.counter, transport: transport}
	return transport
}
