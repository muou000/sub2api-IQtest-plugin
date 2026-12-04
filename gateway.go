package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"local.sub2api/iqtest/internal/modeltrace"
)

const (
	maxParallelModels = 4
	maxResponseSize   = 8 << 20
)

var (
	errIncomplete      = errors.New("response not completed")
	errResponseLimit   = errors.New("response too large")
	errInvalidResponse = errors.New("invalid Responses JSON")
	errInvalidEvent    = errors.New("invalid Responses SSE event")
)

type gateway struct {
	endpoint string
	client   *http.Client
}

type checkResult struct {
	Model          string   `json:"model"`
	Status         string   `json:"status"`
	PredictedModel string   `json:"predicted_model,omitempty"`
	Confidence     *float64 `json:"confidence,omitempty"`
	ParsedCount    *int     `json:"parsed_count,omitempty"`
	ExpectedCount  int      `json:"expected_count,omitempty"`
	ElapsedMS      int64    `json:"elapsed_ms"`
	Error          string   `json:"error,omitempty"`
	Note           string   `json:"note,omitempty"`
	diagnostic     probeDiagnostic
}

type probeDiagnostic struct {
	Code       string `json:"code,omitempty"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Format     string `json:"format,omitempty"`
}

func newGateway(endpoint string, timeout time.Duration) *gateway {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &gateway{endpoint: endpoint, client: &http.Client{
		Transport: transport,
		Timeout:   timeout,
		// The key stays with the operator-configured gateway, including on 30x.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func newPayload(model string) (json.RawMessage, int, error) {
	known, err := modeltrace.ModelTraceGPTModels()
	if err != nil {
		return nil, 0, err
	}
	prompt := "Respond with OK."
	count := 0
	if slices.Contains(known, model) {
		challenge, err := modeltrace.NewModelTraceChallenge()
		if err != nil {
			return nil, 0, err
		}
		prompt, count = challenge.Prompt, challenge.ExpectedCount
	}
	payload, err := json.Marshal(map[string]any{
		"model": model, "stream": true, "store": false,
		"input": []map[string]string{{"role": "user", "content": prompt}},
	})
	return payload, count, err
}

func (g *gateway) check(ctx context.Context, key, model string) (result checkResult) {
	start := time.Now()
	result = checkResult{Model: model, Status: "error"}
	defer func() { result.ElapsedMS = time.Since(start).Milliseconds() }()

	payload, count, err := newPayload(model)
	if err != nil {
		result.Error = "生成检测题失败，请重试。"
		return result
	}
	result.ExpectedCount = count
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.endpoint, bytes.NewReader(payload))
	if err != nil {
		result.Error = "Sub2API 网关地址无效。"
		return result
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		result.Error = gatewayError(ctx, err)
		return result
	}
	defer resp.Body.Close()
	return resultForResponse(ctx, result, resp)
}

func resultForResponse(ctx context.Context, result checkResult, resp *http.Response) checkResult {
	if resp.StatusCode != http.StatusOK {
		result.Error = gatewayStatus(resp.StatusCode)
		return result
	}

	text, format, err := readResponses(resp)
	result.diagnostic.Format = format
	if err != nil {
		code, message := responseFailure(ctx, err)
		result.diagnostic.Code = code
		result.Error = message
		if errors.Is(err, errIncomplete) {
			result.Status = "inconclusive"
		}
		return result
	}
	if result.ExpectedCount == 0 {
		if strings.TrimSpace(text) == "" {
			result.Status = "inconclusive"
			result.Error = "网关已完成响应，回复中没有可供检查的文本。"
		} else {
			result.Status = "available"
			result.Note = "Responses 调用成功。此模型暂无校准指纹。"
		}
		return result
	}
	prediction, err := modeltrace.ModelTracePredict(text, result.ExpectedCount)
	result.ParsedCount = &prediction.ParsedCount
	if err != nil {
		result.Status = "inconclusive"
		if errors.Is(err, modeltrace.ErrInsufficientNumbers) {
			result.Error = "回复中可用于分析的整数不足。"
		} else {
			result.Error = "指纹引擎无法分析本轮样本。"
		}
		return result
	}
	result.PredictedModel = prediction.Model
	result.Confidence = &prediction.Probability
	switch {
	case !prediction.Accepted:
		result.Status = "inconclusive"
		result.Error = "本轮样本未达到指纹库的判定条件。"
	case prediction.Model == result.Model:
		result.Status = "match"
	default:
		result.Status = "mismatch"
	}
	return result
}

func gatewayStatus(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "Sub2API 拒绝了此 API 密钥，请检查密钥是否正确、有效。"
	case http.StatusPaymentRequired:
		return "余额或订阅额度不足，请检查 Sub2API 账户。"
	case http.StatusForbidden:
		return "Sub2API 拒绝访问，请检查密钥分组、模型权限或 IP 限制。"
	case http.StatusTooManyRequests:
		return "Sub2API 限流或额度不足，请检查用量后重试。"
	case http.StatusNotFound:
		return "Sub2API 未找到模型或 Responses 接口。"
	default:
		return fmt.Sprintf("Sub2API 请求失败（HTTP %d），请检查模型和网关状态。", status)
	}
}

func gatewayError(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "Sub2API 响应超时，请稍后重试。"
	case ctx.Err() != nil:
		return "检测请求已取消。"
	default:
		return "读取 Sub2API 响应失败，请检查网关状态。"
	}
}

type responsesOutput struct {
	Status     string `json:"status"`
	OutputText string `json:"output_text"`
	Output     []struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
}

func (o responsesOutput) text() string {
	if o.OutputText != "" {
		return o.OutputText
	}
	var parts []string
	for _, item := range o.Output {
		for _, part := range item.Content {
			if part.Type == "output_text" {
				parts = append(parts, part.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func responseFailure(ctx context.Context, err error) (string, string) {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "response_timeout", "读取上游响应超时。"
	case ctx.Err() != nil:
		return "cancelled", "检测请求已取消。"
	case errors.Is(err, errResponseLimit):
		return "response_limit", "上游响应超过 8 MiB 读取上限。"
	case errors.Is(err, errInvalidEvent):
		return "invalid_sse", "上游流式响应包含无法解析的事件。"
	case errors.Is(err, errInvalidResponse):
		return "invalid_responses_json", "上游响应不是有效的 Responses JSON 或 SSE。"
	case errors.Is(err, errIncomplete):
		return "incomplete_response", "未收到完整的模型回复。"
	default:
		return "response_read", "读取上游响应时连接中断或数据解码失败。"
	}
}

func readResponses(resp *http.Response) (string, string, error) {
	limit := &io.LimitedReader{R: resp.Body, N: maxResponseSize + 1}
	body := bufio.NewReader(limit)
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaType == "text/event-stream" || looksLikeResponsesSSE(body) {
		text, err := streamText(body, limit)
		return text, "sse", err
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return "", "unrecognized", err
	}
	if len(raw) > maxResponseSize {
		return "", "unrecognized", errResponseLimit
	}
	var output responsesOutput
	if err := json.Unmarshal(bytes.TrimPrefix(raw, []byte("\ufeff")), &output); err != nil {
		return "", "unrecognized", errInvalidResponse
	}
	if output.Status != "completed" {
		return "", "json", errIncomplete
	}
	return output.text(), "json", nil
}

func looksLikeResponsesSSE(body *bufio.Reader) bool {
	prefix, _ := body.Peek(32)
	prefix = bytes.TrimSpace(bytes.TrimPrefix(prefix, []byte("\ufeff")))
	return bytes.HasPrefix(prefix, []byte("data:")) || bytes.HasPrefix(prefix, []byte("event:")) ||
		bytes.HasPrefix(prefix, []byte(":")) || bytes.HasPrefix(prefix, []byte("id:")) || bytes.HasPrefix(prefix, []byte("retry:"))
}

type responseStream struct {
	deltas         strings.Builder
	completedParts strings.Builder
}

func (s *responseStream) consume(payload, fallbackType string) (bool, string, error) {
	payload = strings.TrimSpace(payload)
	if payload == "" {
		return false, "", nil
	}
	if payload == "[DONE]" {
		return true, "", errIncomplete
	}
	// Some Codex upstreams concatenate multiple JSON events into one data field.
	decoder := json.NewDecoder(strings.NewReader(payload))
	var messages []json.RawMessage
	for {
		var message json.RawMessage
		err := decoder.Decode(&message)
		if err == io.EOF {
			break
		}
		if err != nil {
			return false, "", errInvalidEvent
		}
		messages = append(messages, message)
	}
	for _, message := range messages {
		var event struct {
			Type     string          `json:"type"`
			Delta    json.RawMessage `json:"delta"`
			Text     json.RawMessage `json:"text"`
			Response json.RawMessage `json:"response"`
		}
		if json.Unmarshal(message, &event) != nil {
			return false, "", errInvalidEvent
		}
		if event.Type == "" {
			event.Type = fallbackType
		}
		switch event.Type {
		case "response.output_text.delta", "response.output_text.done":
			var text string
			value, target := event.Delta, &s.deltas
			if event.Type == "response.output_text.done" {
				value, target = event.Text, &s.completedParts
			}
			if len(value) != 0 && json.Unmarshal(value, &text) != nil {
				return false, "", errInvalidEvent
			}
			target.WriteString(text)
			if target == &s.completedParts {
				target.WriteByte('\n')
			}
		case "response.completed", "response.done", "response.finished":
			var output responsesOutput
			if len(event.Response) != 0 && json.Unmarshal(event.Response, &output) != nil {
				return true, "", errInvalidEvent
			}
			if output.Status != "" && output.Status != "completed" {
				return true, "", errIncomplete
			}
			if text := output.text(); text != "" {
				return true, text, nil
			}
			if text := strings.TrimSpace(s.completedParts.String()); text != "" {
				return true, text, nil
			}
			return true, s.deltas.String(), nil
		case "response.failed", "response.incomplete", "response.cancelled", "response.error", "error":
			return true, "", errIncomplete
		}
	}
	return false, "", nil
}

func streamText(body io.Reader, limit *io.LimitedReader) (string, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), maxResponseSize)
	var data []string
	var eventType string
	var stream responseStream
	flush := func() (bool, string, error) {
		terminal, text, err := stream.consume(strings.Join(data, "\n"), eventType)
		data, eventType = nil, ""
		return terminal, text, err
	}
	first := true
	for scanner.Scan() {
		if limit.N == 0 {
			return "", errResponseLimit
		}
		line := scanner.Text()
		if first {
			line = strings.TrimPrefix(line, "\ufeff")
			first = false
		}
		if line == "" {
			if terminal, text, err := flush(); terminal || err != nil {
				return text, err
			}
			continue
		}
		key, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch key {
		case "data":
			// A standalone [DONE] marker can follow JSON lines without a separator.
			if strings.TrimSpace(value) == "[DONE]" && len(data) != 0 {
				if terminal, text, err := flush(); terminal || err != nil {
					return text, err
				}
			}
			data = append(data, value)
		case "event":
			eventType = value
		}
	}
	if limit.N == 0 || errors.Is(scanner.Err(), bufio.ErrTooLong) {
		return "", errResponseLimit
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if terminal, text, err := flush(); terminal || err != nil {
		return text, err
	}
	return "", errIncomplete
}
