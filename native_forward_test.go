//go:build s2plugin

package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

func TestNativeForwardStreamsHostRequest(t *testing.T) {
	start := testNativeStart()
	start.ProxyUrl = "socks5h://user:proxy-secret@proxy.test:1080"
	start.ContentLength = 4
	start.Headers = map[string]*pluginv1.HeaderValues{
		"authorization":       {Values: []string{"Bearer test-account-secret"}},
		"Cookie":              {Values: []string{"test_session=fake"}},
		"Content-Length":      {Values: []string{"4"}},
		"Connection":          {Values: []string{"Keep-Alive, X-One-Hop"}},
		"X-One-Hop":           {Values: []string{"strip"}},
		"Proxy-Authorization": {Values: []string{"strip"}},
		"X-Multi":             {Values: []string{"one", "two"}},
		"Accept-Encoding":     {Values: []string{"gzip"}},
	}
	stream := testNativeStream(context.Background(), start, nativeChunk("ab"), nativeChunk("cd"), nativeEnd())
	responseData := strings.Repeat("data\n", nativeResponseChunk)
	err := nativeForward(stream, func(proxy *url.URL) http.RoundTripper {
		if proxy == nil || proxy.String() != start.ProxyUrl {
			t.Fatal("host proxy was not preserved")
		}
		return nativeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if stream.read != 1 {
				t.Errorf("dispatch happened after receiving %d frames, want 1", stream.read)
			}
			if req.ContentLength != 4 || req.Host != "chatgpt.com" || req.URL.String() != start.Url {
				t.Errorf("outbound request metadata changed %v", req)
			}
			if req.Header.Get("Authorization") != "Bearer test-account-secret" || req.Header.Get("Cookie") != "test_session=fake" ||
				strings.Join(req.Header.Values("X-Multi"), ",") != "one,two" || req.Header.Get("Accept-Encoding") != "gzip" {
				t.Error("end-to-end request headers changed")
			}
			for _, header := range []string{"Connection", "X-One-Hop", "Proxy-Authorization"} {
				if req.Header.Get(header) != "" {
					t.Errorf("request carried hop-by-hop header %s", header)
				}
			}
			data, err := io.ReadAll(req.Body)
			if err != nil || string(data) != "abcd" || stream.read != len(stream.input) {
				t.Fatalf("request payload or terminal frame changed %q %v", data, err)
			}
			return &http.Response{
				StatusCode: 200, Status: "200 OK", Proto: "HTTP/2.0", ProtoMajor: 2,
				Header: http.Header{
					"Content-Encoding": []string{"gzip"}, "Set-Cookie": []string{"a=1", "b=2"},
					"Connection": []string{"X-Response-Hop"}, "X-Response-Hop": []string{"strip"},
				},
				ContentLength: -1, Body: io.NopCloser(strings.NewReader(responseData)),
			}, nil
		})
	})
	if err != nil || len(stream.output) < 3 {
		t.Fatalf("forward returned %v with %d response frames", err, len(stream.output))
	}
	first := stream.output[0].GetStart()
	if first == nil || first.GetStatusCode() != 200 || first.GetProtocol() != "HTTP/2.0" || first.GetContentLength() != -1 ||
		strings.Join(first.GetHeaders()["Set-Cookie"].GetValues(), ",") != "a=1,b=2" || first.GetHeaders()["Content-Encoding"].GetValues()[0] != "gzip" ||
		first.GetHeaders()["Connection"] != nil || first.GetHeaders()["X-Response-Hop"] != nil {
		t.Fatalf("invalid response start %v", first)
	}
	var assembled strings.Builder
	for _, frame := range stream.output[1 : len(stream.output)-1] {
		data := frame.GetBodyChunk()
		if len(data) == 0 || len(data) > nativeResponseChunk {
			t.Fatal("invalid response chunk size")
		}
		assembled.Write(data)
	}
	end := stream.output[len(stream.output)-1].GetEnd()
	if end == nil || end.GetBytesReceived() != int64(len(responseData)) || assembled.String() != responseData {
		t.Fatal("response payload or byte count changed")
	}
}

func TestNativeForwardRejectsMetadataBeforeDispatch(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*pluginv1.ForwardRequestStart)
		code   string
	}{
		{"missing first-party HTTPS", func(s *pluginv1.ForwardRequestStart) { s.Url = "http://chatgpt.com/backend-api/codex/responses" }, nativeInvalidTarget.code},
		{"origin outside allowlist", func(s *pluginv1.ForwardRequestStart) { s.Url = "https://example.test/backend-api/codex/responses" }, nativeInvalidTarget.code},
		{"host mismatch", func(s *pluginv1.ForwardRequestStart) { s.Host = "example.test" }, nativeInvalidTarget.code},
		{"unexpected port", func(s *pluginv1.ForwardRequestStart) { s.Url = "https://chatgpt.com:8443/backend-api/codex/responses" }, nativeInvalidTarget.code},
		{"first-party unrelated route", func(s *pluginv1.ForwardRequestStart) { s.Url = "https://chatgpt.com/backend-api/files" }, nativeInvalidTarget.code},
		{"account type", func(s *pluginv1.ForwardRequestStart) { s.AccountType = "apikey" }, nativeInvalidRequest.code},
		{"unsupported proxy", func(s *pluginv1.ForwardRequestStart) { s.ProxyUrl = "ftp://user:proxy-secret@proxy.test" }, nativeInvalidProxy.code},
		{"oversize declaration", func(s *pluginv1.ForwardRequestStart) { s.ContentLength = nativeMaxBodyBytes + 1 }, nativeBodyTooLarge.code},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			start := testNativeStart()
			item.mutate(start)
			stream := testNativeStream(context.Background(), start, nativeEnd())
			if err := nativeForward(stream, func(*url.URL) http.RoundTripper {
				t.Fatal("invalid metadata reached transport")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			failure := stream.output[0].GetError()
			if len(stream.output) != 1 || failure.GetCode() != item.code || failure.GetRequestSent() || strings.Contains(failure.GetMessage(), "proxy-secret") {
				t.Errorf("invalid rejection frame %v", failure)
			}
		})
	}
}

func TestNativeForwardBodyFailuresMarkRequestSent(t *testing.T) {
	cases := []struct {
		name   string
		length int64
		frames []*pluginv1.ForwardRequest
		code   string
	}{
		{"short known length", 5, []*pluginv1.ForwardRequest{nativeChunk("abc"), nativeEnd()}, nativeInvalidRequest.code},
		{"missing end", 3, []*pluginv1.ForwardRequest{nativeChunk("abc")}, nativeInvalidRequest.code},
		{"invalid end", 3, []*pluginv1.ForwardRequest{nativeChunk("abc"), {Frame: &pluginv1.ForwardRequest_BodyEnd{BodyEnd: false}}}, nativeInvalidRequest.code},
		{"oversize chunk", -1, []*pluginv1.ForwardRequest{nativeChunk(strings.Repeat("x", nativeMaxFrameBytes+1)), nativeEnd()}, nativeBodyTooLarge.code},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			start := testNativeStart()
			start.ContentLength = item.length
			stream := testNativeStream(context.Background(), start, item.frames...)
			if err := nativeForward(stream, func(*url.URL) http.RoundTripper {
				return nativeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					_, err := io.ReadAll(req.Body)
					return nil, err
				})
			}); err != nil {
				t.Fatal(err)
			}
			failure := stream.output[0].GetError()
			if len(stream.output) != 1 || failure.GetCode() != item.code || !failure.GetRequestSent() {
				t.Errorf("invalid post-dispatch failure %v", failure)
			}
		})
	}
}

func TestNativeForwardReturnsRedirectAndClosesResponse(t *testing.T) {
	start := testNativeStart()
	start.HasBody = false
	stream := testNativeStream(context.Background(), start, nativeEnd())
	body := &nativeTestReadCloser{Reader: strings.NewReader("")}
	calls := 0
	if err := nativeForward(stream, func(*url.URL) http.RoundTripper {
		return nativeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			if stream.read != 2 || req.Body != http.NoBody || req.ContentLength != 0 {
				t.Error("bodyless request does not have valid framing")
			}
			return &http.Response{StatusCode: 307, Header: http.Header{"Location": []string{"https://example.test/"}}, Body: body}, nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !body.closed || len(stream.output) != 2 || streamedStatus(stream) != 307 || stream.output[1].GetEnd() == nil {
		t.Fatal("expected the redirect and terminal response in one round trip")
	}
}

func TestNativeForwardCancellationAndResponseErrors(t *testing.T) {
	t.Run("context canceled during dispatch", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stream := testNativeStream(ctx, testNativeStart(), nativeEnd())
		err := nativeForward(stream, func(*url.URL) http.RoundTripper {
			return nativeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				cancel()
				return nil, req.Context().Err()
			})
		})
		if !errors.Is(err, context.Canceled) || len(stream.output) != 0 {
			t.Fatalf("unexpected cancellation %v %v", err, stream.output)
		}
	})
	t.Run("response read failed", func(t *testing.T) {
		stream := testNativeStream(context.Background(), testNativeStart(), nativeEnd())
		responseBody := &nativeTestReadCloser{Reader: nativeReaderFunc(func(buf []byte) (int, error) {
			return copy(buf, "partial"), errors.New("fake private error")
		})}
		err := nativeForward(stream, func(*url.URL) http.RoundTripper {
			return nativeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: responseBody}, nil
			})
		})
		if err != nil || !responseBody.closed || len(stream.output) != 3 {
			t.Fatalf("unexpected response failure %v %v", err, stream.output)
		}
		failure := stream.output[2].GetError()
		if failure.GetCode() != nativeResponseFailed.code || !failure.GetRequestSent() || failure.GetMessage() == "fake private error" {
			t.Errorf("unexpected response error frame %v", failure)
		}
	})
}

func TestNativeProxyTransportPreservesConfiguration(t *testing.T) {
	pool := &nativeTransportPool{byProxy: make(map[string]nativePoolEntry)}
	request, _ := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", nil)
	for _, raw := range []string{"http://proxy.test:8080", "https://proxy.test:8443", "socks5://proxy.test:1080", "socks5h://proxy.test:1080"} {
		proxy, err := nativeProxyURL(raw)
		if err != nil {
			t.Fatal(err)
		}
		transport := pool.transport(proxy).(*http.Transport)
		configured, err := transport.Proxy(request)
		if err != nil || configured.String() != raw || !transport.DisableCompression || pool.transport(proxy) != transport {
			t.Errorf("proxy transport did not retain configuration %q", raw)
		}
	}
	if direct := pool.transport(nil).(*http.Transport); direct.Proxy != nil || !direct.DisableCompression {
		t.Fatal("direct transport would use an implicit proxy or compression")
	}
	for _, raw := range []string{"http://proxy.test:0", "http://proxy.test:", "https://proxy.test/?mode=other", "socks5://proxy.test/path"} {
		if _, err := nativeProxyURL(raw); err == nil {
			t.Errorf("expected invalid proxy to be rejected %q", raw)
		}
	}
}

func TestNativeSupportedHostTargets(t *testing.T) {
	for _, raw := range []string{
		"https://chatgpt.com/backend-api/codex/responses/compact",
		"https://chatgpt.com/backend-api/codex/realtime/calls?intent=quicksilver&architecture=avas",
		"https://chatgpt.com/backend-api/codex/alpha/search",
		"https://chatgpt.com/backend-api/codex/images/generations",
		"https://api.openai.com/v1/responses/input_tokens",
	} {
		if _, err := nativeTargetURL(raw, ""); err != nil {
			t.Errorf("stock host destination rejected %q", raw)
		}
	}
}

func testNativeStart() *pluginv1.ForwardRequestStart {
	return &pluginv1.ForwardRequestStart{
		Method: http.MethodPost, Url: "https://chatgpt.com/backend-api/codex/responses", Host: "chatgpt.com",
		Platform: "openai", AccountType: "oauth", HasBody: true,
	}
}

func nativeChunk(chunk string) *pluginv1.ForwardRequest {
	return &pluginv1.ForwardRequest{Frame: &pluginv1.ForwardRequest_BodyChunk{BodyChunk: []byte(chunk)}}
}

func nativeEnd() *pluginv1.ForwardRequest {
	return &pluginv1.ForwardRequest{Frame: &pluginv1.ForwardRequest_BodyEnd{BodyEnd: true}}
}

type nativeTestStream struct {
	ctx    context.Context
	input  []*pluginv1.ForwardRequest
	output []*pluginv1.ForwardResponse
	read   int
}

func testNativeStream(ctx context.Context, start *pluginv1.ForwardRequestStart, frames ...*pluginv1.ForwardRequest) *nativeTestStream {
	return &nativeTestStream{
		ctx:   ctx,
		input: append([]*pluginv1.ForwardRequest{{Frame: &pluginv1.ForwardRequest_Start{Start: start}}}, frames...),
	}
}

func (s *nativeTestStream) Context() context.Context { return s.ctx }
func (s *nativeTestStream) Recv() (*pluginv1.ForwardRequest, error) {
	if s.read == len(s.input) {
		return nil, io.EOF
	}
	frame := s.input[s.read]
	s.read++
	return frame, nil
}

func (s *nativeTestStream) Send(frame *pluginv1.ForwardResponse) error {
	s.output = append(s.output, frame)
	return nil
}

func streamedStatus(stream *nativeTestStream) int32 {
	return stream.output[0].GetStart().GetStatusCode()
}

type nativeRoundTripFunc func(*http.Request) (*http.Response, error)

func (f nativeRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type nativeReaderFunc func([]byte) (int, error)

func (f nativeReaderFunc) Read(buf []byte) (int, error) { return f(buf) }

type nativeTestReadCloser struct {
	io.Reader
	closed bool
}

func (r *nativeTestReadCloser) Close() error { r.closed = true; return nil }
