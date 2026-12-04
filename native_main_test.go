//go:build s2plugin

package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	hcplugin "github.com/hashicorp/go-plugin"
)

func TestNativePluginProcess(t *testing.T) {
	if os.Getenv("IQTEST_NATIVE_TEST_CHILD") == "1" {
		main()
	}
}

func TestNativeHostHandshake(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestNativePluginProcess$")
	cmd.Env = append(os.Environ(), "IQTEST_NATIVE_TEST_CHILD=1")
	client := hcplugin.NewClient(&hcplugin.ClientConfig{
		HandshakeConfig: pluginv1.HandshakeConfig, Plugins: pluginv1.ClientPluginMap(),
		Cmd: cmd, AllowedProtocols: []hcplugin.Protocol{hcplugin.ProtocolGRPC}, StartTimeout: 15 * time.Second,
	})
	defer client.Kill()
	rpc, err := client.Client()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := rpc.Dispense(pluginv1.TransportPluginName)
	if err != nil {
		t.Fatal(err)
	}
	api := raw.(*pluginv1.TransportClient).TransportPluginClient
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	info, err := api.GetInfo(ctx, &pluginv1.GetInfoRequest{})
	if err != nil || info.GetPluginId() != nativeID || info.GetPluginVersion() != nativeVersion {
		t.Fatalf("GetInfo: %v %v", info, err)
	}
	bind, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := bind.Addr().String()
	_ = bind.Close()
	const key = "example-test-secret"
	settings, _ := json.Marshal(pluginSettings{
		Enabled: true, APIKey: key, GatewayURL: "http://127.0.0.1:1", Models: []string{"gpt-6.2-sol"},
		Interval: "30m", HistoryWindow: "168h", Listen: address, HistoryFile: filepath.Join(t.TempDir(), "history.json"),
	})
	validation, err := api.ValidateConfig(ctx, &pluginv1.ValidateConfigRequest{ConfigJson: settings})
	if err != nil || !validation.GetValid() {
		t.Fatalf("ValidateConfig: %v %v", validation.GetMessage(), err)
	}
	applied, err := api.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: validation.GetNormalizedConfigJson()})
	if err != nil || !applied.GetApplied() {
		t.Fatalf("ApplyConfig: %v %v", applied, err)
	}
	status, err := api.Health(ctx, &pluginv1.HealthRequest{})
	if err != nil || !status.GetHealthy() || strings.Contains(status.GetStatusJson(), key) || !strings.Contains(status.GetStatusJson(), `"configured":true`) {
		t.Fatalf("Health: %v %v", status, err)
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get("http://" + address + "/iqtest/api/history")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || strings.Contains(string(body), key) || !strings.Contains(string(body), "gpt-6.2-sol") {
		t.Fatal("report route did not expose the configured model securely")
	}
	applied, err = api.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: []byte(`{"enabled":false}`)})
	if err != nil || !applied.GetApplied() {
		t.Fatalf("disable scheduler: %v %v", applied, err)
	}
}
