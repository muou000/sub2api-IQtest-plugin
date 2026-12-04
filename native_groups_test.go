//go:build s2plugin

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"google.golang.org/grpc"
)

type mockNativeGroupHost struct {
	pluginv1.HostServiceClient
	accounts []*pluginv1.AccountInfo
	calls    int
	resolved []int64
	identity func(int64) (*pluginv1.ResolveOutboundIdentityResponse, error)
	listErr  error
}

func (m *mockNativeGroupHost) ListAccounts(_ context.Context, req *pluginv1.ListAccountsRequest, _ ...grpc.CallOption) (*pluginv1.ListAccountsResponse, error) {
	m.calls++
	if req.GetPlatform() != "openai" || req.GetAccountType() != "oauth" {
		return nil, errors.New("incorrect directory filter")
	}
	if m.listErr != nil {
		return nil, m.listErr
	}
	return &pluginv1.ListAccountsResponse{Accounts: m.accounts}, nil
}

func (m *mockNativeGroupHost) ResolveOutboundIdentity(_ context.Context, req *pluginv1.ResolveOutboundIdentityRequest, _ ...grpc.CallOption) (*pluginv1.ResolveOutboundIdentityResponse, error) {
	id := req.GetAccountId()
	m.resolved = append(m.resolved, id)
	if m.identity != nil {
		return m.identity(id)
	}
	return &pluginv1.ResolveOutboundIdentityResponse{
		Found: true, AccountId: id, Platform: "openai", AccountType: "oauth",
		Token: fmt.Sprintf("sensitive-token-%d", id), ProxyUrl: "http://proxy-user:proxy-secret@127.0.0.1:8080",
		Headers: map[string]*pluginv1.HeaderValues{
			"chatgpt-account-id": {Values: []string{"private-account-tag"}},
			"user-agent":         {Values: []string{"Host-Selected-Client/1.2.3"}},
			"originator":         {Values: []string{"host-originator"}},
			"version":            {Values: []string{"1.2.3"}},
			"Cookie":             {Values: []string{"forbidden-cookie"}},
			"X-Unknown":          {Values: []string{"forbidden-header"}},
			"Authorization":      {Values: []string{"forbidden-authorization"}},
		},
	}, nil
}

type mockNativeGroupTransport func(*http.Request) (*http.Response, error)

func (f mockNativeGroupTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestNativeGroupDirectoryRotationAndCredentials(t *testing.T) {
	plugin := &nativePlugin{}
	host := &mockNativeGroupHost{accounts: []*pluginv1.AccountInfo{
		{Id: 32, Platform: "openai", AccountType: "oauth", Name: "private-name", Schedulable: true, MetadataJson: []byte(`{"GroupIDs":[9,9],"group_ids":[9],"Proxy":{"Password":"metadata-secret"}}`)},
		{Id: 13, Platform: "openai", AccountType: "oauth", Schedulable: true, MetadataJson: []byte(`{"group_ids":[9]}`)},
		{Id: 12, Platform: "openai", AccountType: "oauth", Schedulable: true, IsShadow: true, MetadataJson: []byte(`{"GroupIDs":[9]}`)},
		{Id: 11, Platform: "openai", AccountType: "oauth", MetadataJson: []byte(`{"GroupIDs":[9,27,0]}`)},
		{Id: 10, Platform: "openai", AccountType: "apikey", Schedulable: true, MetadataJson: []byte(`{"GroupIDs":[77]}`)},
		{Id: 9, Platform: "anthropic", AccountType: "oauth", Schedulable: true, MetadataJson: []byte(`{"GroupIDs":[66]}`)},
	}}
	plugin.groups.client = host
	factory := func(proxy *url.URL) *http.Client {
		if proxy == nil || proxy.Host != "127.0.0.1:8080" || proxy.User.Username() != "proxy-user" {
			t.Error("failed to pass the scoped account proxy")
		}
		return &http.Client{Transport: mockNativeGroupTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() != nativeGroupResponsesURL || req.Method != http.MethodPost || req.Header.Get("Accept") != "text/event-stream" || req.Header.Get("OpenAI-Beta") != "responses=experimental" {
				t.Error("incorrect official Responses request")
			}
			if req.Header.Get("ChatGPT-Account-ID") != "private-account-tag" || req.Header.Get("User-Agent") != "Host-Selected-Client/1.2.3" || req.Header.Get("Originator") != "host-originator" || !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer sensitive-token-") {
				t.Error("missing scoped official identity headers")
			}
			if req.Header.Get("Cookie") != "" || req.Header.Get("X-Unknown") != "" {
				t.Error("unexpected identity header forwarded")
			}
			var payload struct {
				Model, Instructions string
				Store               *bool
				Stream              bool
				Input               []struct {
					Role    string
					Content []struct{ Type, Text string }
				}
			}
			if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || payload.Model != "unclassified-fixture" || payload.Instructions == "" || payload.Store == nil || *payload.Store || !payload.Stream || len(payload.Input) != 1 || payload.Input[0].Role != "user" || len(payload.Input[0].Content) != 1 || payload.Input[0].Content[0].Type != "input_text" || payload.Input[0].Content[0].Text != "Respond with OK." {
				t.Error("incorrect Codex probe payload")
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"OK\"}\n\ndata: {\"type\":\"response.completed\"}\n\n"))}, nil
		})}
	}
	for range 3 {
		results, err := plugin.groups.probe(t.Context(), nil, []string{"unclassified-fixture"}, factory)
		if err != nil || len(results) != 2 || results[0].GroupID != 9 || results[0].GroupName != "分组 #9" || len(results[0].Results) != 1 || results[0].Results[0].Status != "available" || results[1].GroupID != 27 || results[1].Error == "" {
			t.Fatalf("unexpected group results: %+v, err=%v", results, err)
		}
		data, _ := json.Marshal(results)
		for _, secret := range []string{"sensitive-token-", "private-account-tag", "private-name", "proxy-secret", "metadata-secret"} {
			if strings.Contains(string(data), secret) {
				t.Error("group results exposed account data")
			}
		}
	}
	if !slices.Equal(host.resolved, []int64{13, 32, 13}) {
		t.Fatalf("unexpected rotation: %v", host.resolved)
	}
	before := host.calls
	status, message := plugin.groupStatus()
	if before != host.calls || message != "" || len(status) != 2 || status[0] != (groupSummary{ID: 9, Name: "分组 #9", SchedulableAccounts: 2}) || status[1].SchedulableAccounts != 0 {
		t.Fatalf("unexpected passive group status: %v, %q", status, message)
	}
	status[0].Name = "modified by caller"
	again, _ := plugin.groupStatus()
	if again[0].Name != "分组 #9" {
		t.Fatal("the returned summaries should not alias the directory cache")
	}
	unavailable, err := plugin.groups.probe(t.Context(), []int64{77}, []string{"unclassified-fixture"}, factory)
	if err != nil || len(unavailable) != 1 || unavailable[0].GroupID != 77 || unavailable[0].Error == "" || len(host.resolved) != 3 {
		t.Fatalf("unexpected unavailable group results: %+v, %v", unavailable, err)
	}
}

func TestNativeGroupDirectorySanitizesHostErrors(t *testing.T) {
	plugin := &nativePlugin{}
	host := &mockNativeGroupHost{listErr: errors.New("secret information from host")}
	plugin.groups.client = host
	factory := func(*url.URL) *http.Client {
		t.Fatal("an unavailable account must not reach OpenAI")
		return nil
	}
	if _, err := plugin.groups.probe(t.Context(), nil, nil, factory); err != errNativeGroupDirectory {
		t.Fatalf("unexpected directory error: %v", err)
	}
	_, message := plugin.groupStatus()
	if message != errNativeGroupDirectory.Error() {
		t.Fatalf("unexpected status: %q", message)
	}
	host.listErr = nil
	host.accounts = []*pluginv1.AccountInfo{{Id: 9, Platform: "openai", AccountType: "oauth", Schedulable: true, MetadataJson: []byte(`{"GroupIDs":[4]}`)}}
	host.identity = func(int64) (*pluginv1.ResolveOutboundIdentityResponse, error) {
		return &pluginv1.ResolveOutboundIdentityResponse{Found: true, AccountId: 21, Platform: "openai", AccountType: "oauth", Token: "sensitive-token"}, nil
	}
	runs, err := plugin.groups.probe(t.Context(), []int64{4}, []string{"unclassified-fixture"}, factory)
	if err != nil || len(runs) != 1 || runs[0].Error == "" || strings.Contains(runs[0].Error, "sensitive-token") {
		t.Fatalf("unexpected identity mismatch result: %+v, %v", runs, err)
	}
}

func TestNativeGroupProbeDoesNotFollowRedirect(t *testing.T) {
	client := newNativeGroupClient(nil)
	var calls atomic.Int32
	client.Transport = mockNativeGroupTransport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		if req.URL.String() != nativeGroupResponsesURL {
			t.Error("unexpected request destination")
		}
		return &http.Response{
			StatusCode: http.StatusTemporaryRedirect,
			Header:     http.Header{"Location": {"https://example.test/another-origin"}},
			Body:       io.NopCloser(strings.NewReader("confidential upstream body")),
		}, nil
	})
	result := probeNativeGroupModel(t.Context(), client, http.Header{"Authorization": {"Bearer sensitive-token"}}, "unclassified-fixture")
	if calls.Load() != 1 || result.Status != "error" || result.Error != "OpenAI OAuth 上游返回 HTTP 307" {
		t.Fatalf("unexpected direct probe result: %+v", result)
	}
}
