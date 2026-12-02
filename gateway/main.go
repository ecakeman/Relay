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
)

type route struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Disabled bool   `json:"disabled,omitempty"`
}
type config struct {
	Token     string
	Routes    map[string][]route
	Providers map[string]provider
	Timeout   time.Duration
	Rate      int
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
			for _, ip := range ips {
				if !ip.IP.IsGlobalUnicast() || ip.IP.IsPrivate() || ip.IP.IsLoopback() || ip.IP.IsLinkLocalUnicast() {
					continue
				}
				conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
				if err == nil {
					return conn, nil
				}
			}
			return nil, errors.New("no reachable public upstream address")
		}
	}
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func run() error {
	var handler http.Handler
	var db *store
	addr := env("GATEWAY_ADDR", ":8081")
	if len(os.Args) == 2 && os.Args[1] == "--mock" {
		handler = mockHandler()
		addr = env("MOCK_ADDR", ":8090")
	} else {
		if len(os.Args) != 1 {
			return errors.New("usage: relay-gateway [--mock]")
		}
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		db, err = openStore(env("GATEWAY_DB", "./data/gateway.db"))
		if err != nil {
			return err
		}
		defer db.db.Close()
		handler = newServer(cfg, db).handler()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
		close(done)
	}()
	slog.Info("listening", "address", addr)
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		<-done
		return nil
	}
	return err
}

func main() {
	if err := run(); err != nil {
		slog.Error("startup failed", "error", err)
		os.Exit(1)
	}
}
