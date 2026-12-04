package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"local.sub2api/iqtest/internal/modeltrace"
)

const gatewayTimeout = 120 * time.Second

type config struct {
	address  string
	endpoint string
	apiKey   string
	models   []string
	interval time.Duration
	window   time.Duration
	dataFile string
}

func loadConfig(env func(string) string) (config, error) {
	var cfg config
	var err error
	if cfg.endpoint, err = responsesEndpoint(env("IQTEST_SUB2API_URL")); err != nil {
		return cfg, err
	}
	cfg.apiKey = strings.TrimSpace(env("IQTEST_API_KEY"))
	if !validAPIKey(cfg.apiKey) {
		return config{}, errors.New("请设置服务端 Sub2API 密钥 IQTEST_API_KEY")
	}
	if cfg.models, err = configuredModels(env("IQTEST_MODELS")); err != nil {
		return config{}, err
	}
	if cfg.interval, err = configuredDuration(env, "IQTEST_INTERVAL", 30*time.Minute); err != nil {
		return config{}, err
	}
	if cfg.window, err = configuredDuration(env, "IQTEST_HISTORY_WINDOW", 7*24*time.Hour); err != nil {
		return config{}, err
	}
	cfg.address = strings.TrimSpace(env("IQTEST_LISTEN"))
	if cfg.address == "" {
		cfg.address = "127.0.0.1:8099"
	}
	cfg.dataFile = strings.TrimSpace(env("IQTEST_DATA_FILE"))
	if cfg.dataFile == "" {
		cfg.dataFile = "iqtest-history.json"
	}
	return cfg, nil
}

func configuredDuration(env func(string) string, name string, fallback time.Duration) (time.Duration, error) {
	setting := strings.TrimSpace(env(name))
	if setting == "" {
		return fallback, nil
	}
	duration, err := time.ParseDuration(setting)
	if err != nil || duration < time.Second {
		return 0, fmt.Errorf("%s 必须是至少 1 秒的有效时长，例如 30m 或 168h", name)
	}
	return duration, nil
}

func configuredModels(setting string) ([]string, error) {
	if strings.TrimSpace(setting) == "" {
		return nil, errors.New("请在 IQTEST_MODELS 中设置至少一个检测模型")
	}
	known, err := modeltrace.ModelTraceGPTModels()
	if err != nil || len(known) == 0 {
		return nil, errors.New("无法读取 ModelTrace 指纹库")
	}
	supported := make(map[string]bool, len(known))
	for _, model := range known {
		supported[model] = true
	}
	var selected []string
	seen := make(map[string]bool)
	for _, raw := range strings.Split(setting, ",") {
		model := strings.TrimSpace(raw)
		if !supported[model] {
			return nil, errors.New("IQTEST_MODELS 包含指纹库中未支持的模型或空模型名")
		}
		if !seen[model] {
			selected = append(selected, model)
			seen[model] = true
		}
	}
	return selected, nil
}

func responsesEndpoint(base string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("请设置 IQTEST_SUB2API_URL 为 Sub2API 基础地址，例如 http://127.0.0.1:8080")
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1") + "/v1/responses"
	u.RawPath = ""
	return u.String(), nil
}
