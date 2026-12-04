//go:build !js

package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"

	"local.sub2api/iqtest/internal/modeltrace"
)

const (
	pagePath     = "/iqtest/"
	maxBatches   = 4
	maxInputSize = 4 << 10
)

type application struct {
	models       []string
	allowed      map[string]bool
	gateway      *gateway
	trustedProxy netip.Addr
	mu           sync.Mutex
	active       map[[sha256.Size]byte]struct{}
}

func configuredModels(setting string) ([]string, error) {
	known, err := modeltrace.ModelTraceGPTModels()
	if err != nil || len(known) == 0 {
		return nil, errors.New("无法读取 ModelTrace 指纹库")
	}
	if strings.TrimSpace(setting) == "" {
		return known, nil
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
			return nil, fmt.Errorf("IQTEST_MODELS 包含指纹库中未支持的模型 %q", model)
		}
		if !seen[model] {
			selected = append(selected, model)
			seen[model] = true
		}
	}
	return selected, nil
}

func newApplication(models []string, gateway *gateway) *application {
	allowed := make(map[string]bool, len(models))
	for _, model := range models {
		allowed[model] = true
	}
	return &application{models: models, allowed: allowed, gateway: gateway, active: make(map[[sha256.Size]byte]struct{})}
}

func (a *application) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "no-referrer")

	if r.URL.Path == pagePath+"api/check" {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeProblem(w, http.StatusMethodNotAllowed, "请使用 POST 发起检测。")
			return
		}
		a.check(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeProblem(w, http.StatusMethodNotAllowed, "请求方法不受支持。")
		return
	}

	switch r.URL.Path {
	case "/", "/iqtest":
		http.Redirect(w, r, pagePath, http.StatusTemporaryRedirect)
	case pagePath + "api/config":
		writeJSON(w, http.StatusOK, struct {
			Models   []string `json:"models"`
			MaxBatch int      `json:"max_models_per_run"`
		}{a.models, maxModels})
	case pagePath, pagePath + "app.js", pagePath + "style.css":
		a.servePage(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (a *application) servePage(w http.ResponseWriter, r *http.Request) {
	file := strings.TrimPrefix(r.URL.Path, pagePath)
	mediaType := "text/html; charset=utf-8"
	switch file {
	case "":
		file = "index.html"
	case "app.js":
		mediaType = "text/javascript; charset=utf-8"
	case "style.css":
		mediaType = "text/css; charset=utf-8"
	}
	data, err := webFiles.ReadFile("web/" + file)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	if r.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
}

func (a *application) check(w http.ResponseWriter, r *http.Request) {
	// Authorization is explicitly supplied by the user. Cookies are never used.
	site := r.Header.Get("Sec-Fetch-Site")
	if site != "" && site != "same-origin" && site != "none" {
		writeProblem(w, http.StatusForbidden, "请从 Sub2API 同源页面打开降智检测。")
		return
	}
	key := bearerKey(r.Header.Values("Authorization"))
	if key == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeProblem(w, http.StatusUnauthorized, "请输入有效格式的 Sub2API API 密钥。")
		return
	}
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		writeProblem(w, http.StatusUnsupportedMediaType, "检测请求必须使用 JSON。")
		return
	}

	var input struct {
		Models []string `json:"models"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxInputSize)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&input)
	if err == nil && decoder.Decode(new(json.RawMessage)) != io.EOF {
		writeProblem(w, http.StatusBadRequest, "检测请求只能包含一个 JSON 对象。")
		return
	}
	if err != nil || len(input.Models) < 1 || len(input.Models) > maxModels {
		writeProblem(w, http.StatusBadRequest, fmt.Sprintf("每轮请选择 1 至 %d 个模型。", maxModels))
		return
	}
	seen := make(map[string]bool, len(input.Models))
	for _, model := range input.Models {
		if !a.allowed[model] || seen[model] {
			writeProblem(w, http.StatusBadRequest, "请选择已启用且不重复的模型。")
			return
		}
		seen[model] = true
	}

	clientIP, ok := a.clientIP(r)
	if !ok {
		writeProblem(w, http.StatusForbidden, "检测服务未收到可信反向代理提供的客户端 IP，请联系站点管理员。")
		return
	}
	digest := sha256.Sum256([]byte(key))
	if !a.reserve(digest) {
		w.Header().Set("Retry-After", "5")
		writeProblem(w, http.StatusTooManyRequests, "已有检测正在进行或服务繁忙，请稍后重试。")
		return
	}
	defer a.release(digest)

	results := make([]checkResult, len(input.Models))
	var jobs sync.WaitGroup
	for i, model := range input.Models {
		jobs.Add(1)
		go func(i int, model string) {
			defer jobs.Done()
			results[i] = a.gateway.check(r.Context(), key, model, clientIP)
		}(i, model)
	}
	jobs.Wait()
	writeJSON(w, http.StatusOK, struct {
		Results []checkResult `json:"results"`
	}{Results: results})
}

func (a *application) clientIP(r *http.Request) (string, bool) {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return "", false
	}
	ip, err := netip.ParseAddr(peer)
	if err != nil {
		return "", false
	}
	if !a.trustedProxy.IsValid() {
		return ip.Unmap().WithZone("").String(), true
	}
	values := r.Header.Values("X-IQTest-Client-IP")
	if ip.Unmap() != a.trustedProxy || len(values) != 1 {
		return "", false
	}
	forwarded, err := netip.ParseAddr(strings.TrimSpace(values[0]))
	if err != nil || forwarded.Zone() != "" {
		return "", false
	}
	return forwarded.Unmap().String(), true
}

func bearerKey(headers []string) string {
	if len(headers) != 1 {
		return ""
	}
	scheme, key, found := strings.Cut(headers[0], " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || len(key) == 0 || len(key) > 512 {
		return ""
	}
	for _, ch := range key {
		if ch < 33 || ch > 126 || ch == ',' {
			return ""
		}
	}
	return key
}

func (a *application) reserve(digest [sha256.Size]byte) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, busy := a.active[digest]; busy || len(a.active) >= maxBatches {
		return false
	}
	a.active[digest] = struct{}{}
	return true
}

func (a *application) release(digest [sha256.Size]byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.active, digest)
}

func writeProblem(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
	}{Error: message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
