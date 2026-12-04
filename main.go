//go:build !js

package main

import (
	"context"
	"embed"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

//go:embed web/index.html web/app.js web/style.css
var webFiles embed.FS

const gatewayTimeout = 120 * time.Second

func main() {
	endpoint, err := responsesEndpoint(os.Getenv("IQTEST_SUB2API_URL"))
	if err != nil {
		log.Fatal(err)
	}
	models, err := configuredModels(os.Getenv("IQTEST_MODELS"))
	if err != nil {
		log.Fatal(err)
	}

	address := os.Getenv("IQTEST_LISTEN")
	if address == "" {
		address = "127.0.0.1:8099"
	}
	app := newApplication(models, newGateway(endpoint, gatewayTimeout))
	if proxy := strings.TrimSpace(os.Getenv("IQTEST_TRUSTED_PROXY")); proxy != "" {
		addr, err := netip.ParseAddr(proxy)
		if err != nil || addr.Zone() != "" {
			log.Fatal("IQTEST_TRUSTED_PROXY 必须是直接连接检测服务的反向代理 IP")
		}
		app.trustedProxy = addr.Unmap()
	}
	server := &http.Server{
		Addr:              address,
		Handler:           app,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      gatewayTimeout + 15*time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errorsCh := make(chan error, 1)
	go func() {
		log.Printf("降智检测服务监听 %s/iqtest/", address)
		errorsCh <- server.ListenAndServe()
	}()
	select {
	case err := <-errorsCh:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	case <-ctx.Done():
		stop()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if server.Shutdown(shutdown) != nil {
			_ = server.Close()
		}
	}
}

func responsesEndpoint(base string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("请设置 IQTEST_SUB2API_URL 为 Sub2API 基础地址，例如 http://127.0.0.1:8080")
	}
	// Accept both the site base and the OpenAI client's conventional /v1 base.
	u.Path = strings.TrimRight(u.Path, "/")
	u.Path = strings.TrimSuffix(u.Path, "/v1") + "/v1/responses"
	u.RawPath = ""
	return u.String(), nil
}
