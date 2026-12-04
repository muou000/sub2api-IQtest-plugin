//go:build s2plugin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	hcplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
)

const (
	nativeGroupResponsesURL = "https://chatgpt.com/backend-api/codex/responses"
	nativeGroupRefresh      = 20 * time.Second
	nativeGroupRPCTimeout   = 10 * time.Second
)

var errNativeGroupDirectory = errors.New("宿主 OpenAI OAuth 账号目录暂不可用")

// The host grants the client access only to the plugin's declared account scope.
// The cache keeps group statistics and rotation cursors. The account list and
// outbound identities belong to individual requests.
type nativeGroupDirectory struct {
	initMu sync.Mutex
	broker *hcplugin.GRPCBroker
	conn   *grpc.ClientConn
	cancel context.CancelFunc
	id     uint32

	mu         sync.Mutex
	client     pluginv1.HostServiceClient
	generation uint64
	issued     uint64
	published  uint64
	summaries  []groupSummary
	message    string
	lastPicked map[int64]int64
}

func (p *nativePlugin) SetHostBroker(broker *hcplugin.GRPCBroker) {
	p.groups.initMu.Lock()
	defer p.groups.initMu.Unlock()
	p.groups.broker = broker
}

func (p *nativePlugin) InitHostServices(ctx context.Context, req *pluginv1.InitHostServicesRequest) (*pluginv1.InitHostServicesResponse, error) {
	d := &p.groups
	d.initMu.Lock()
	defer d.initMu.Unlock()
	id := req.GetHostServiceId()
	if req.GetHostServiceApiVersion() < pluginv1.HostServiceAPIVersion || id == 0 || d.broker == nil {
		return &pluginv1.InitHostServicesResponse{Message: "分组发现需要宿主账号目录协议 v2"}, nil
	}
	if d.conn != nil && d.id == id {
		return &pluginv1.InitHostServicesResponse{Ready: true}, nil
	}
	if ctx.Err() != nil {
		return &pluginv1.InitHostServicesResponse{Message: errNativeGroupDirectory.Error()}, nil
	}
	// The broker sets the local gRPC transport and uses a bounded dial itself.
	conn, err := d.broker.Dial(id)
	if err != nil {
		return &pluginv1.InitHostServicesResponse{Message: errNativeGroupDirectory.Error()}, nil
	}
	if ctx.Err() != nil {
		_ = conn.Close()
		return &pluginv1.InitHostServicesResponse{Message: errNativeGroupDirectory.Error()}, nil
	}
	if d.cancel != nil {
		d.cancel()
	}
	if d.conn != nil {
		_ = d.conn.Close()
	}
	refreshCtx, cancel := context.WithCancel(context.Background())
	d.conn, d.cancel, d.id = conn, cancel, id
	d.mu.Lock()
	d.client = pluginv1.NewHostServiceClient(conn)
	d.generation++
	d.summaries = nil
	d.message = "正在读取宿主 OpenAI OAuth 分组"
	d.mu.Unlock()
	go d.refresh(refreshCtx)
	return &pluginv1.InitHostServicesResponse{Ready: true}, nil
}

func (d *nativeGroupDirectory) refresh(ctx context.Context) {
	ticker := time.NewTicker(nativeGroupRefresh)
	defer ticker.Stop()
	for ctx.Err() == nil {
		_, _, _, _ = d.list(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (p *nativePlugin) groupStatus() ([]groupSummary, string) {
	d := &p.groups
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client == nil {
		return []groupSummary{}, errNativeGroupDirectory.Error()
	}
	return append([]groupSummary{}, d.summaries...), d.message
}

type nativeGroupAccounts struct {
	summary  groupSummary
	eligible []int64
}

func (d *nativeGroupDirectory) list(ctx context.Context) (map[int64]*nativeGroupAccounts, []int64, pluginv1.HostServiceClient, error) {
	d.mu.Lock()
	client, generation := d.client, d.generation
	d.issued++
	sequence := d.issued
	d.mu.Unlock()
	if client == nil {
		return nil, nil, nil, errNativeGroupDirectory
	}

	rpcCtx, cancel := context.WithTimeout(ctx, nativeGroupRPCTimeout)
	defer cancel()
	response, err := client.ListAccounts(rpcCtx, &pluginv1.ListAccountsRequest{Platform: "openai", AccountType: "oauth"})
	if err != nil || response == nil {
		if ctx.Err() == nil {
			d.publish(generation, sequence, nil, errNativeGroupDirectory.Error())
		}
		return nil, nil, nil, errNativeGroupDirectory
	}
	groups, ids := collectNativeGroups(response.GetAccounts())
	summaries := make([]groupSummary, 0, len(ids))
	for _, id := range ids {
		summaries = append(summaries, groups[id].summary)
	}
	message := ""
	if len(ids) == 0 {
		message = "宿主未返回包含 OpenAI OAuth 账号的分组"
	}
	if !d.publish(generation, sequence, summaries, message) {
		return nil, nil, nil, errNativeGroupDirectory
	}
	return groups, ids, client, nil
}

func (d *nativeGroupDirectory) publish(generation, sequence uint64, summaries []groupSummary, message string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.generation != generation {
		return false
	}
	if sequence >= d.published {
		d.published = sequence
		d.summaries = summaries
		d.message = message
	}
	return true
}

func collectNativeGroups(accounts []*pluginv1.AccountInfo) (map[int64]*nativeGroupAccounts, []int64) {
	groups := make(map[int64]*nativeGroupAccounts)
	for _, account := range accounts {
		if account.GetId() <= 0 || account.GetPlatform() != "openai" || account.GetAccountType() != "oauth" {
			continue
		}
		var metadata struct {
			// The pinned Account struct is marshaled without JSON tags.
			GroupIDs []int64 `json:"GroupIDs"`
			SnakeIDs []int64 `json:"group_ids"`
		}
		if json.Unmarshal(account.GetMetadataJson(), &metadata) != nil {
			continue
		}
		for _, id := range append(metadata.GroupIDs, metadata.SnakeIDs...) {
			if id <= 0 {
				continue
			}
			group := groups[id]
			if group == nil {
				group = &nativeGroupAccounts{summary: groupSummary{ID: id, Name: nativeGroupName(id)}}
				groups[id] = group
			}
			if account.GetSchedulable() && !account.GetIsShadow() {
				group.eligible = append(group.eligible, account.GetId())
			}
		}
	}
	ids := make([]int64, 0, len(groups))
	for id, group := range groups {
		ids = append(ids, id)
		slices.Sort(group.eligible)
		group.eligible = slices.Compact(group.eligible)
		group.summary.SchedulableAccounts = len(group.eligible)
	}
	slices.Sort(ids)
	return groups, ids
}

func nativeGroupName(id int64) string {
	return fmt.Sprintf("分组 #%d", id)
}

func (d *nativeGroupDirectory) pick(groupID int64, accounts []int64) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lastPicked == nil {
		d.lastPicked = make(map[int64]int64)
	}
	last := d.lastPicked[groupID]
	index := sort.Search(len(accounts), func(i int) bool { return accounts[i] > last })
	if index == len(accounts) {
		index = 0
	}
	picked := accounts[index]
	d.lastPicked[groupID] = picked
	return picked
}

func (p *nativePlugin) probeGroups(ctx context.Context, groups []int64, models []string) ([]groupRun, error) {
	return p.groups.probe(ctx, groups, models, newNativeGroupClient)
}

type nativeGroupClientFactory func(*url.URL) *http.Client

func (d *nativeGroupDirectory) probe(ctx context.Context, configuredGroups []int64, models []string, clientFactory nativeGroupClientFactory) ([]groupRun, error) {
	groups, observed, directory, err := d.list(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	wanted := configuredGroups
	if len(wanted) == 0 {
		wanted = observed
	}
	runs := make([]groupRun, 0, len(wanted))
	seen := make(map[int64]bool, len(wanted))
	for _, id := range wanted {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		run := groupRun{GroupID: id, GroupName: nativeGroupName(id)}
		group := groups[id]
		switch {
		case group == nil:
			run.Error = "宿主账号目录中未找到该分组"
		case len(group.eligible) == 0:
			run.Error = "分组中没有可调度的 OpenAI OAuth 账号"
		default:
			accountID := d.pick(id, group.eligible)
			run.Results, run.Error = sampleNativeGroupAccount(ctx, directory, accountID, models, clientFactory)
		}
		runs = append(runs, run)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return runs, nil
}

func sampleNativeGroupAccount(ctx context.Context, directory pluginv1.HostServiceClient, id int64, models []string, clientFactory nativeGroupClientFactory) ([]checkResult, string) {
	rpcCtx, cancel := context.WithTimeout(ctx, nativeGroupRPCTimeout)
	identity, err := directory.ResolveOutboundIdentity(rpcCtx, &pluginv1.ResolveOutboundIdentityRequest{AccountId: id})
	cancel()
	if err != nil || !identity.GetFound() || identity.GetAccountId() != id || identity.GetPlatform() != "openai" || identity.GetAccountType() != "oauth" || !nativeGroupTokenValid(identity.GetToken()) {
		return nil, "宿主未能为抽样账号提供 OpenAI OAuth 出站凭据"
	}
	proxy, err := nativeProxyURL(identity.GetProxyUrl())
	if err != nil {
		return nil, "抽样账号的出站代理配置无效"
	}
	client := clientFactory(proxy)
	defer client.CloseIdleConnections()
	headers := nativeGroupHeaders(identity)
	results := make([]checkResult, len(models))
	indices := make(chan int, len(models))
	for i := range models {
		indices <- i
	}
	close(indices)
	var workers sync.WaitGroup
	for range min(maxParallelModels, len(models)) {
		workers.Go(func() {
			for i := range indices {
				if ctx.Err() != nil {
					return
				}
				results[i] = probeNativeGroupModel(ctx, client, headers, models[i])
			}
		})
	}
	workers.Wait()
	return results, ""
}

func nativeGroupTokenValid(token string) bool {
	return token != "" && strings.IndexFunc(token, func(r rune) bool { return r <= ' ' || r >= 0x7f }) < 0
}

func nativeGroupHeaders(identity *pluginv1.ResolveOutboundIdentityResponse) http.Header {
	headers := make(http.Header)
	for key, entry := range identity.GetHeaders() {
		switch http.CanonicalHeaderKey(key) {
		case "Chatgpt-Account-Id", "X-Openai-Fedramp", "User-Agent", "Originator", "Version", "Openai-Beta":
			for _, value := range entry.GetValues() {
				if value != "" && strings.IndexFunc(value, func(r rune) bool { return r < ' ' || r == 0x7f }) < 0 {
					headers.Add(key, value)
				}
			}
		}
	}
	headers.Set("Authorization", "Bearer "+identity.GetToken())
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "text/event-stream")
	headers.Set("OpenAI-Beta", "responses=experimental")
	return headers
}

func newNativeGroupClient(proxy *url.URL) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if proxy != nil {
		transport.Proxy = http.ProxyURL(proxy)
	}
	transport.MaxResponseHeaderBytes = 1 << 20
	return &http.Client{
		Transport: transport, Timeout: gatewayTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func nativeGroupPayload(model string) ([]byte, int, error) {
	raw, count, err := newPayload(model)
	if err != nil {
		return nil, 0, err
	}
	var probe struct {
		Input []struct {
			Content string `json:"content"`
		} `json:"input"`
	}
	if json.Unmarshal(raw, &probe) != nil || len(probe.Input) != 1 || probe.Input[0].Content == "" {
		return nil, 0, errors.New("invalid group diagnostic prompt")
	}
	// Match the input item shape and instructions field used by the host's
	// account test for the upstream Codex Responses endpoint.
	body, err := json.Marshal(map[string]any{
		"model": model, "stream": true, "store": false,
		"instructions": "You are a helpful assistant. Follow the user's instructions.",
		"input": []any{map[string]any{"type": "message", "role": "user", "content": []map[string]string{{
			"type": "input_text", "text": probe.Input[0].Content,
		}}}},
	})
	return body, count, err
}

func probeNativeGroupModel(ctx context.Context, client *http.Client, headers http.Header, model string) (result checkResult) {
	started := time.Now()
	result = checkResult{Model: model, Status: "error"}
	defer func() { result.ElapsedMS = time.Since(started).Milliseconds() }()
	body, count, err := nativeGroupPayload(model)
	if err != nil {
		result.Error = "生成检测负载失败"
		return result
	}
	result.ExpectedCount = count
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, nativeGroupResponsesURL, bytes.NewReader(body))
	if err != nil {
		result.Error = "无法建立 OpenAI OAuth 检测请求"
		return result
	}
	req.Header = headers.Clone()
	resp, err := client.Do(req)
	if err != nil {
		result.diagnostic.Code = "upstream_connect"
		if errors.Is(err, context.DeadlineExceeded) {
			result.diagnostic.Code = "upstream_timeout"
			result.Error = "OpenAI OAuth 上游响应超时"
		} else {
			result.Error = "OpenAI OAuth 上游连接失败"
		}
		return result
	}
	defer resp.Body.Close()
	result.diagnostic.HTTPStatus = resp.StatusCode
	if resp.StatusCode != http.StatusOK {
		result.diagnostic.Code = "upstream_http_status"
		result.Error = fmt.Sprintf("OpenAI OAuth 上游返回 HTTP %d", resp.StatusCode)
		return result
	}
	return resultForResponse(ctx, result, resp)
}
