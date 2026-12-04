//go:build s2plugin

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

const (
	nativeID         = "local.muou000.sub2api-iqtest"
	nativeVersion    = "0.4.2"
	nativeCapability = "openai.oauth.outbound_transport.v1"
	defaultModel     = "gpt-6-sol"
)

type pluginSettings struct {
	Enabled       bool     `json:"enabled"`
	GroupIDs      []string `json:"group_ids"`
	Models        []string `json:"models"`
	Interval      string   `json:"interval"`
	HistoryWindow string   `json:"history_window"`
	Listen        string   `json:"listen"`
	HistoryFile   string   `json:"history_file"`
}

type nativePlan struct {
	settings pluginSettings
	config   config
	groupIDs []int64
}

type nativePlugin struct {
	pluginv1.UnimplementedTransportPluginServer
	groups nativeGroupDirectory

	mu           sync.Mutex
	desired      nativePlan
	revision     uint64
	active       *nativeReport
	runtimeError string
	startWorker  sync.Once
	wake         chan struct{}
}

type nativeReport struct {
	server *http.Server
	runner *scheduler
	cancel context.CancelFunc
	done   chan struct{}
}

func main() {
	pluginv1.Serve(&nativePlugin{})
}

func parsePluginSettings(raw []byte) (nativePlan, error) {
	settings := pluginSettings{
		Interval: "30m", HistoryWindow: "168h", Listen: "127.0.0.1:8099",
		Models: []string{}, GroupIDs: []string{},
	}
	if len(raw) != 0 && (strings.TrimSpace(string(raw)) == "null" || json.Unmarshal(raw, &settings) != nil) {
		return nativePlan{}, errors.New("检测配置必须为一个合法 JSON 对象")
	}
	fields := map[string]string{"interval": settings.Interval, "history_window": settings.HistoryWindow}
	env := func(name string) string { return fields[name] }
	interval, err := configuredDuration(env, "interval", 30*time.Minute)
	if err != nil {
		return nativePlan{}, err
	}
	window, err := configuredDuration(env, "history_window", 168*time.Hour)
	if err != nil {
		return nativePlan{}, err
	}
	settings.Interval, settings.HistoryWindow = interval.String(), window.String()
	settings.Listen = strings.TrimSpace(settings.Listen)
	if settings.Listen == "" {
		settings.Listen = "127.0.0.1:8099"
	}
	host, portText, err := net.SplitHostPort(settings.Listen)
	port, portErr := strconv.Atoi(portText)
	if err != nil || host == "" || portErr != nil || port < 1 || port > 65535 {
		return nativePlan{}, errors.New("报告监听地址应包含主机和端口，例如 127.0.0.1:8099")
	}
	settings.HistoryFile = strings.TrimSpace(settings.HistoryFile)
	dataFile := settings.HistoryFile
	if dataFile == "" {
		dataFile = filepath.Join("data", "iqtest-history.json")
	}
	settings.Models = append([]string{}, settings.Models...)
	models := []string{defaultModel}
	if len(settings.Models) != 0 {
		models, err = configuredModels(strings.Join(settings.Models, ","))
		if err != nil {
			return nativePlan{}, err
		}
		settings.Models = models
	}
	ids := make([]int64, 0, len(settings.GroupIDs))
	canonicalIDs := make([]string, 0, len(settings.GroupIDs))
	seen := make(map[int64]bool)
	for _, entry := range settings.GroupIDs {
		id, err := strconv.ParseInt(strings.TrimSpace(entry), 10, 64)
		if err != nil || id <= 0 {
			return nativePlan{}, errors.New("分组 ID 应为正整数")
		}
		if !seen[id] {
			ids = append(ids, id)
			canonicalIDs = append(canonicalIDs, strconv.FormatInt(id, 10))
			seen[id] = true
		}
	}
	settings.GroupIDs = canonicalIDs
	return nativePlan{settings: settings, groupIDs: ids, config: config{
		address: settings.Listen, dataFile: dataFile, interval: interval, window: window, models: models,
	}}, nil
}

func (p *nativePlugin) GetInfo(context.Context, *pluginv1.GetInfoRequest) (*pluginv1.GetInfoResponse, error) {
	return &pluginv1.GetInfoResponse{
		PluginId: nativeID, PluginVersion: nativeVersion,
		ProtocolVersion: pluginv1.ProtocolVersion, TransportApiVersion: pluginv1.TransportAPIVersion,
		Capabilities: []string{nativeCapability},
	}, nil
}

func (p *nativePlugin) Health(context.Context, *pluginv1.HealthRequest) (*pluginv1.HealthResponse, error) {
	p.mu.Lock()
	active, desiredEnabled, runtimeError := p.active, p.desired.settings.Enabled, p.runtimeError
	p.mu.Unlock()
	groups, discoveryError := p.groupStatus()
	status := struct {
		Configured     bool           `json:"configured"`
		Running        bool           `json:"running"`
		NextRunAt      *time.Time     `json:"next_run_at,omitempty"`
		TotalRuns      int            `json:"total_runs"`
		ReportPath     string         `json:"report_path"`
		Message        string         `json:"message"`
		Groups         []groupSummary `json:"groups"`
		DiscoveryError string         `json:"discovery_error,omitempty"`
		RuntimeError   string         `json:"runtime_error,omitempty"`
	}{ReportPath: pagePath, Configured: desiredEnabled, Message: "定时检测已暂停",
		Groups: append([]groupSummary{}, groups...), DiscoveryError: discoveryError, RuntimeError: runtimeError}
	if desiredEnabled {
		status.Message = "正在启动检测报告服务"
	}
	if runtimeError != "" {
		status.Message = "配置已保存，报告服务启动遇到问题"
	}
	if active != nil {
		snapshot := active.runner.snapshot(1)
		status.Running = snapshot.Running
		status.NextRunAt = snapshot.NextRunAt
		status.TotalRuns = snapshot.TotalRuns
		status.Message = "定时检测已启用"
	}
	data, _ := json.Marshal(status)
	return &pluginv1.HealthResponse{Healthy: true, Message: status.Message, StatusJson: string(data)}, nil
}

func (p *nativePlugin) ValidateConfig(_ context.Context, req *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	plan, err := parsePluginSettings(req.GetConfigJson())
	if err != nil {
		return &pluginv1.ValidateConfigResponse{Message: err.Error()}, nil
	}
	canonical, _ := json.Marshal(plan.settings)
	return &pluginv1.ValidateConfigResponse{Valid: true, NormalizedConfigJson: canonical}, nil
}

func (p *nativePlugin) ApplyConfig(ctx context.Context, req *pluginv1.ApplyConfigRequest) (*pluginv1.ApplyConfigResponse, error) {
	plan, err := parsePluginSettings(req.GetConfigJson())
	if err != nil {
		return &pluginv1.ApplyConfigResponse{Message: err.Error()}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.startWorker.Do(func() {
		p.wake = make(chan struct{}, 1)
		go p.reconcileReports()
	})
	p.mu.Lock()
	changed := !reflect.DeepEqual(plan, p.desired)
	if changed {
		p.desired = plan
		p.revision++
		p.runtimeError = ""
	}
	p.mu.Unlock()
	if changed {
		select {
		case p.wake <- struct{}{}:
		default:
		}
	}
	// Configuration persistence must not depend on the report listener or filesystem.
	return &pluginv1.ApplyConfigResponse{Applied: true}, nil
}

func (p *nativePlugin) reconcileReports() {
	var applied uint64
	for range p.wake {
		for {
			p.mu.Lock()
			plan, revision := p.desired, p.revision
			if revision == applied {
				p.mu.Unlock()
				break
			}
			old := p.active
			p.active = nil
			p.mu.Unlock()
			if old != nil {
				old.stop()
			}
			var report *nativeReport
			var err error
			if plan.settings.Enabled {
				report, err = p.startNativeReport(plan)
			}
			p.mu.Lock()
			if revision != p.revision {
				p.mu.Unlock()
				if report != nil {
					report.stop()
				}
				continue
			}
			if err == nil {
				p.active = report
				p.runtimeError = ""
				applied = revision
				p.mu.Unlock()
				break
			}
			p.runtimeError = err.Error()
			p.mu.Unlock()
			timer := time.NewTimer(15 * time.Second)
			select {
			case <-p.wake:
				timer.Stop()
			case <-timer.C:
			}
		}
	}
}

func (p *nativePlugin) TestConfig(_ context.Context, req *pluginv1.TestConfigRequest) (*pluginv1.TestConfigResponse, error) {
	if _, err := parsePluginSettings(req.GetConfigJson()); err != nil {
		return &pluginv1.TestConfigResponse{Message: err.Error()}, nil
	}
	return &pluginv1.TestConfigResponse{Success: true, Message: "配置格式有效。分组检测结果在定时任务完成后展示。"}, nil
}

func (p *nativePlugin) startNativeReport(plan nativePlan) (*nativeReport, error) {
	cfg := plan.config
	listener, err := net.Listen("tcp", cfg.address)
	if err != nil {
		return nil, errors.New("无法监听报告端口。请检查监听地址和端口占用，例如旧检测服务是否仍在运行。")
	}
	now := time.Now()
	store, err := openHistory(cfg.dataFile, now.Add(-cfg.window))
	if err != nil {
		_ = listener.Close()
		return nil, errors.New("无法初始化历史文件。请检查文件路径、格式和 Sub2API 进程的写入权限。")
	}
	runner := newScheduler(cfg, nil, store, now)
	runner.probeLogPath = cfg.dataFile + ".log"
	runner.probeGrouped = func(ctx context.Context) ([]groupRun, error) {
		return p.probeGroups(ctx, plan.groupIDs, cfg.models)
	}
	runner.listGroups = p.groupStatus
	// The host also applies settings in short-lived validation processes.
	if earliest := now.Add(20 * time.Second); runner.next.Before(earliest) {
		runner.next = earliest.UTC()
	}
	scheduleCtx, cancel := context.WithCancel(context.Background())
	report := &nativeReport{runner: runner, cancel: cancel, done: make(chan struct{})}
	report.server = &http.Server{
		Handler: &application{runner: runner}, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	go func() {
		defer close(report.done)
		runner.loop(scheduleCtx)
	}()
	go func() {
		if err := report.server.Serve(listener); err != nil {
			cancel()
		}
	}()
	return report, nil
}

func (r *nativeReport) stop() {
	r.cancel()
	_ = r.server.Close()
	select {
	case <-r.done:
	case <-time.After(4 * time.Second):
	}
}
