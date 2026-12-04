package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"syscall/js"

	"local.sub2api/iqtest/internal/modeltrace"
)

func main() {
	models, err := modeltrace.ModelTraceGPTModels()
	if err != nil {
		return
	}
	config := struct {
		Models    []string `json:"models"`
		MaxModels int      `json:"max_models_per_run"`
	}{models, maxModels}
	challenge := js.FuncOf(func(_ js.Value, args []js.Value) any {
		request, expected, err := newPayload(args[0].String())
		if err != nil {
			return nil
		}
		data, _ := json.Marshal(struct {
			Request  json.RawMessage `json:"request"`
			Expected int             `json:"expected"`
		}{request, expected})
		return string(data)
	})
	score := js.FuncOf(func(_ js.Value, args []js.Value) any {
		result := checkResult{Model: args[0].String(), ExpectedCount: args[1].Int(), Status: "error"}
		payload := args[4]
		size := payload.Get("length").Int()
		if size > maxResponseSize {
			result.Error = "Sub2API 响应超过检测大小限制。"
		} else {
			body := make([]byte, size)
			js.CopyBytesToGo(body, payload)
			response := &http.Response{
				StatusCode: args[2].Int(),
				Header:     http.Header{"Content-Type": []string{args[3].String()}},
				Body:       io.NopCloser(bytes.NewReader(body)),
			}
			result = resultForResponse(context.Background(), result, response)
		}
		data, _ := json.Marshal(result)
		return string(data)
	})
	configuration, _ := json.Marshal(config)
	js.Global().Call("iqtestRegister", string(configuration), maxResponseSize, challenge, score)
	select {}
}
