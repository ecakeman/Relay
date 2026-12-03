package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
)

type route struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Disabled bool   `json:"disabled,omitempty"`
}
type config struct {
	Token        string
	Routes       map[string][]route
	Providers    map[string]provider
	Timeout      time.Duration
	Rate         int
	RedisAddr    string
	RedisTimeout time.Duration
}

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func loadConfig() (config, error) {
	c := config{Token: os.Getenv("INTERNAL_TOKEN"), Providers: make(map[string]provider)}
	if c.Token == "" {
		return c, errors.New("INTERNAL_TOKEN must be set")
	}
	var err error
	c.Timeout, err = time.ParseDuration(env("GATEWAY_TIMEOUT", "30s"))
	if err != nil || c.Timeout <= 0 {
		return c, errors.New("invalid GATEWAY_TIMEOUT")
	}
	c.Rate, err = strconv.Atoi(env("GATEWAY_RATE_PER_MINUTE", "120"))
	if err != nil || c.Rate < 1 {
		return c, errors.New("invalid GATEWAY_RATE_PER_MINUTE")
	}
	c.RedisAddr = env("GATEWAY_REDIS_ADDR", "127.0.0.1:6379")
	if _, _, err := net.SplitHostPort(c.RedisAddr); err != nil {
		return c, errors.New("invalid GATEWAY_REDIS_ADDR")
	}
	c.RedisTimeout, err = time.ParseDuration(env("GATEWAY_REDIS_TIMEOUT", "500ms"))
	if err != nil || c.RedisTimeout <= 0 {
		return c, errors.New("invalid GATEWAY_REDIS_TIMEOUT")
	}
	allowPrivate, err := strconv.ParseBool(env("GATEWAY_ALLOW_PRIVATE_UPSTREAM", "false"))
	if err != nil {
		return c, errors.New("invalid GATEWAY_ALLOW_PRIVATE_UPSTREAM")
	}
	for _, pair := range []struct{ name, base string }{{"openai", "https://api.openai.com"}, {"anthropic", "https://api.anthropic.com"}} {
		key := os.Getenv(strings.ToUpper(pair.name) + "_API_KEY")
		if key == "" {
			continue
		}
		base := env(strings.ToUpper(pair.name)+"_BASE_URL", pair.base)
		u, err := url.Parse(base)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(allowPrivate && u.Scheme == "http")) {
			return c, fmt.Errorf("invalid %s base URL", pair.name)
		}
		c.Providers[pair.name] = &channel{name: pair.name, base: strings.TrimRight(base, "/"), key: key, client: providerClient(allowPrivate)}
	}
	if len(c.Providers) == 0 {
		return c, errors.New("set OPENAI_API_KEY or ANTHROPIC_API_KEY for an upstream")
	}
	op := route{Provider: "openai", Model: env("OPENAI_MODEL", "gpt-4o-mini")}
	an := route{Provider: "anthropic", Model: env("ANTHROPIC_MODEL", "claude-haiku-4-5")}
	c.Routes = map[string][]route{"relay-chat": {op, an}, "relay-messages": {an, op}}
	if raw := os.Getenv("GATEWAY_ROUTES"); raw != "" {
		c.Routes = nil
		if err := json.Unmarshal([]byte(raw), &c.Routes); err != nil {
			return c, errors.New("invalid GATEWAY_ROUTES JSON")
		}
	}
	if len(c.Routes) == 0 {
		return c, errors.New("empty route map")
	}
	for alias, routes := range c.Routes {
		if !identifier.MatchString(alias) || len(routes) == 0 {
			return c, errors.New("invalid route alias or empty list")
		}
		for _, r := range routes {
			if (r.Provider != "openai" && r.Provider != "anthropic") || strings.TrimSpace(r.Model) == "" {
				return c, errors.New("invalid upstream route")
			}
		}
	}
	return c, nil
}

func providerClient(allowPrivate bool) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	if !allowPrivate {
		t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			var dialErr error
			for _, ip := range ips {
				if !ip.IP.IsGlobalUnicast() || ip.IP.IsPrivate() || ip.IP.IsLoopback() || ip.IP.IsLinkLocalUnicast() {
					continue
				}
				conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
				if err == nil {
					return conn, nil
				}
				dialErr = err
			}
			if dialErr != nil {
				return nil, dialErr
			}
			return nil, errors.New("no public upstream address")
		}
	}
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) == 2 && os.Args[1] == "--mock" {
		return serveListeners(ctx, env("MOCK_ADDR", ":8090"), mockHandler(), "", nil)
	}
	if len(os.Args) != 1 {
		return errors.New("usage: relay-gateway [--mock]")
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	db, err := openStore(env("GATEWAY_DB", "./data/gateway.db"))
	if err != nil {
		return err
	}
	defer db.db.Close()
	control, err := newControlServer(db, cfg.Token, os.Getenv("GATEWAY_GRPC_TLS_CERT"), os.Getenv("GATEWAY_GRPC_TLS_KEY"))
	if err != nil {
		return err
	}
	limiter := newRedisRateLimiter(cfg.RedisAddr, cfg.Rate, cfg.RedisTimeout)
	defer limiter.client.Close()
	return serveListeners(ctx, env("GATEWAY_ADDR", ":8081"), newServer(cfg, db, limiter).handler(), env("GATEWAY_GRPC_ADDR", ":9090"), control)
}

func serveListeners(ctx context.Context, httpAddr string, handler http.Handler, grpcAddr string, control *grpc.Server) error {
	publicListener, err := net.Listen("tcp", httpAddr)
	if err != nil {
		return err
	}
	defer publicListener.Close()
	requestCtx, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	public := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10, BaseContext: func(net.Listener) context.Context { return requestCtx }}
	results := make(chan error, 2)
	if control != nil {
		internal, err := net.Listen("tcp", grpcAddr)
		if err != nil {
			return err
		}
		slog.Info("control listening", "address", internal.Addr().String())
		go func() { results <- control.Serve(internal) }()
	}
	slog.Info("http listening", "address", publicListener.Addr().String())
	go func() { results <- public.Serve(publicListener) }()
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-results:
	}
	cancelRequests()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	grpcDone := make(chan struct{})
	if control != nil {
		go func() { stopControl(control, 10*time.Second); close(grpcDone) }()
	} else {
		close(grpcDone)
	}
	if err := public.Shutdown(shutdown); err != nil {
		serveErr = errors.Join(serveErr, err, public.Close())
	}
	<-grpcDone
	return serveErr
}

func stopControl(control *grpc.Server, grace time.Duration) {
	timer := time.AfterFunc(grace, control.Stop)
	defer timer.Stop()
	control.GracefulStop()
}

func main() {
	if err := run(); err != nil {
		slog.Error("startup failed", "error", err)
		os.Exit(1)
	}
}
