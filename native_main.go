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
	nativeVersion    = "0.3.0"
	nativeCapability = "openai.oauth.outbound_transport.v1"
)

type pluginSettings struct {
	Enabled       bool     `json:"enabled"`
	GatewayURL    string   `json:"gateway_url"`
	APIKey        string   `json:"api_key,omitempty"`
	Models        []string `json:"models"`
	Interval      string   `json:"interval"`
	HistoryWindow string   `json:"history_window"`
	Listen        string   `json:"listen"`
	HistoryFile   string   `json:"history_file"`
}

type nativePlugin struct {
	pluginv1.UnimplementedTransportPluginServer
	mu      sync.Mutex
	applied pluginSettings
	active  *nativeReport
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

func parsePluginSettings(raw []byte) (pluginSettings, config, error) {
	settings := pluginSettings{
		GatewayURL: "http://127.0.0.1:8080", Interval: "30m", HistoryWindow: "168h",
		Listen: "127.0.0.1:8099", HistoryFile: "", Models: []string{},
	}
	if len(raw) != 0 {
		if strings.TrimSpace(string(raw)) == "null" || json.Unmarshal(raw, &settings) != nil {
			return settings, config{}, errors.New("检测配置必须为一个合法 JSON 对象")
		}
	}
	settings.GatewayURL = strings.TrimSpace(settings.GatewayURL)
	settings.APIKey = strings.TrimSpace(settings.APIKey)
	settings.Interval = strings.TrimSpace(settings.Interval)
	settings.HistoryWindow = strings.TrimSpace(settings.HistoryWindow)
	settings.Listen = strings.TrimSpace(settings.Listen)
	settings.HistoryFile = strings.TrimSpace(settings.HistoryFile)
	settings.Models = append([]string{}, settings.Models...)

	if !settings.Enabled {
		return settings, config{}, nil
	}
	host, portText, err := net.SplitHostPort(settings.Listen)
	port, portErr := strconv.Atoi(portText)
	if err != nil || net.ParseIP(host) == nil || portErr != nil || port < 1 || port > 65535 {
		return settings, config{}, errors.New("报告监听地址应为 IP 和端口，例如 127.0.0.1:8099")
	}
	if settings.HistoryFile != "" && !filepath.IsAbs(settings.HistoryFile) {
		return settings, config{}, errors.New("历史文件应填写服务器上的绝对路径")
	}
	fields := map[string]string{
		"IQTEST_SUB2API_URL": settings.GatewayURL, "IQTEST_API_KEY": settings.APIKey,
		"IQTEST_MODELS": strings.Join(settings.Models, ","), "IQTEST_INTERVAL": settings.Interval,
		"IQTEST_HISTORY_WINDOW": settings.HistoryWindow, "IQTEST_LISTEN": settings.Listen,
		"IQTEST_DATA_FILE": settings.HistoryFile,
	}
	cfg, err := loadConfig(func(name string) string { return fields[name] })
	if err != nil {
		return settings, config{}, err
	}
	if settings.HistoryFile == "" {
		cfg.dataFile = filepath.Join("data", "iqtest-history.json")
	}
	settings.Models = cfg.models
	settings.Interval = cfg.interval.String()
	settings.HistoryWindow = cfg.window.String()
	return settings, cfg, nil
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
	active := p.active
	p.mu.Unlock()
	status := struct {
		Configured bool       `json:"configured"`
		Running    bool       `json:"running"`
		NextRunAt  *time.Time `json:"next_run_at,omitempty"`
		TotalRuns  int        `json:"total_runs"`
		ReportPath string     `json:"report_path"`
		Message    string     `json:"message"`
	}{Configured: active != nil, ReportPath: pagePath, Message: "定时检测已暂停"}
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
	settings, _, err := parsePluginSettings(req.GetConfigJson())
	if err != nil {
		return &pluginv1.ValidateConfigResponse{Message: err.Error()}, nil
	}
	canonical, _ := json.Marshal(settings)
	return &pluginv1.ValidateConfigResponse{Valid: true, NormalizedConfigJson: canonical}, nil
}

func (p *nativePlugin) ApplyConfig(ctx context.Context, req *pluginv1.ApplyConfigRequest) (*pluginv1.ApplyConfigResponse, error) {
	settings, cfg, err := parsePluginSettings(req.GetConfigJson())
	if err != nil {
		return &pluginv1.ApplyConfigResponse{Message: err.Error()}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if reflect.DeepEqual(settings, p.applied) && p.active != nil {
		return &pluginv1.ApplyConfigResponse{Applied: true}, nil
	}
	previous := p.applied
	if p.active != nil {
		p.active.stop()
		p.active = nil
	}
	if settings.Enabled {
		p.active, err = startNativeReport(cfg)
		if err != nil {
			if previous.Enabled {
				_, oldConfig, _ := parsePluginSettings(mustMarshalSettings(previous))
				p.active, _ = startNativeReport(oldConfig)
			}
			return &pluginv1.ApplyConfigResponse{Message: err.Error()}, nil
		}
	}
	p.applied = settings
	return &pluginv1.ApplyConfigResponse{Applied: true}, nil
}

func mustMarshalSettings(settings pluginSettings) []byte {
	raw, _ := json.Marshal(settings)
	return raw
}

func (p *nativePlugin) TestConfig(_ context.Context, req *pluginv1.TestConfigRequest) (*pluginv1.TestConfigResponse, error) {
	if _, _, err := parsePluginSettings(req.GetConfigJson()); err != nil {
		return &pluginv1.TestConfigResponse{Message: err.Error()}, nil
	}
	return &pluginv1.TestConfigResponse{Success: true, Message: "配置格式有效。模型调用结果在定时任务完成后展示。"}, nil
}

func startNativeReport(cfg config) (*nativeReport, error) {
	listener, err := net.Listen("tcp", cfg.address)
	if err != nil {
		return nil, errors.New("无法监听报告端口，请检查监听地址和端口占用")
	}
	now := time.Now()
	store, err := openHistory(cfg.dataFile, now.Add(-cfg.window))
	if err != nil {
		_ = listener.Close()
		return nil, errors.New("无法初始化历史文件，请检查路径、格式和写入权限")
	}
	runner := newScheduler(cfg, newGateway(cfg.endpoint, gatewayTimeout), store, now)
	// The host applies saved settings to short-lived validation processes, too.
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
