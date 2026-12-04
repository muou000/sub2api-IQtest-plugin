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
	"google.golang.org/grpc"
)

type fixtureHost struct {
	pluginv1.UnimplementedHostServiceServer
}

func (fixtureHost) ListAccounts(context.Context, *pluginv1.ListAccountsRequest) (*pluginv1.ListAccountsResponse, error) {
	return &pluginv1.ListAccountsResponse{Accounts: []*pluginv1.AccountInfo{{
		Id: 19, Platform: "openai", AccountType: "oauth", Schedulable: true,
		MetadataJson: []byte(`{"GroupIDs":[8]}`),
	}}}, nil
}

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
	transport := raw.(*pluginv1.TransportClient)
	api := transport.TransportPluginClient
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	brokerID := transport.Broker.NextId()
	go transport.Broker.AcceptAndServe(brokerID, func(options []grpc.ServerOption) *grpc.Server {
		server := grpc.NewServer(options...)
		pluginv1.RegisterHostServiceServer(server, fixtureHost{})
		return server
	})
	init, err := api.InitHostServices(ctx, &pluginv1.InitHostServicesRequest{
		HostServiceId: brokerID, HostServiceApiVersion: pluginv1.HostServiceAPIVersion,
	})
	if err != nil || !init.GetReady() {
		t.Fatalf("InitHostServices: %v %v", init, err)
	}
	waitUntil(t, func() bool {
		status, err := api.Health(ctx, &pluginv1.HealthRequest{})
		return err == nil && strings.Contains(status.GetStatusJson(), `"id":"8"`)
	})
	info, err := api.GetInfo(ctx, &pluginv1.GetInfoRequest{})
	if err != nil || info.GetPluginId() != nativeID || info.GetPluginVersion() != nativeVersion {
		t.Fatalf("GetInfo: %v %v", info, err)
	}
	bind, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := bind.Addr().String()
	defer bind.Close()
	settings, _ := json.Marshal(pluginSettings{
		Enabled: true, GroupIDs: []string{"7"}, Models: []string{"gpt-6.2-sol"},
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
	waitUntil(t, func() bool {
		status, err := api.Health(ctx, &pluginv1.HealthRequest{})
		return err == nil && status.GetHealthy() && strings.Contains(status.GetStatusJson(), `"runtime_error":`)
	})
	_ = bind.Close()
	settings, _ = json.Marshal(pluginSettings{
		Enabled: true, GroupIDs: []string{"8"}, Models: []string{"gpt-6.2-sol"},
		Interval: "30m", HistoryWindow: "168h", Listen: address, HistoryFile: filepath.Join(t.TempDir(), "history.json"),
	})
	applied, err = api.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: settings})
	if err != nil || !applied.GetApplied() {
		t.Fatalf("apply updated settings: %v %v", applied, err)
	}
	var body []byte
	waitUntil(t, func() bool {
		resp, err := (&http.Client{Timeout: 300 * time.Millisecond}).Get("http://" + address + "/iqtest/api/history")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		body, err = io.ReadAll(resp.Body)
		return err == nil && resp.StatusCode == http.StatusOK
	})
	if !strings.Contains(string(body), "gpt-6.2-sol") {
		t.Fatal("report route did not expose the configured model")
	}
	applied, err = api.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: []byte(`{"enabled":false}`)})
	if err != nil || !applied.GetApplied() {
		t.Fatalf("disable scheduler: %v %v", applied, err)
	}
}
