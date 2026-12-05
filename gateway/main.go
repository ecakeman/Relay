package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/segmentio/kafka-go"
)

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func run() error {
	gin.SetMode(gin.ReleaseMode)
	key, err := newAEAD(os.Getenv("RELAY_MASTER_KEY"))
	if err != nil {
		return err
	}
	ttl, err := time.ParseDuration(env("LEASE_TTL", "30s"))
	if err != nil || ttl < time.Second {
		return errors.New("LEASE_TTL must be at least 1s")
	}
	heartbeatInterval, err := time.ParseDuration(env("HEARTBEAT_INTERVAL", "15s"))
	if err != nil || heartbeatInterval < 100*time.Millisecond {
		return errors.New("HEARTBEAT_INTERVAL must be at least 100ms")
	}
	brokers := strings.Split(env("KAFKA_BROKERS", "kafka:9092"), ",")
	for i := range brokers {
		brokers[i] = strings.TrimSpace(brokers[i])
		if brokers[i] == "" {
			return errors.New("empty Kafka broker address")
		}
	}
	j, err := openJournal(env("STATE_DIR", "/data"))
	if err != nil {
		return fmt.Errorf("open gateway journal: %w", err)
	}
	defer func() {
		if j.db != nil {
			_ = j.db.Close()
		}
	}()
	db := redis.NewClient(&redis.Options{Addr: env("REDIS_ADDR", "redis:6379"), MaxRetries: -1, DialTimeout: 2 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, ContextTimeoutEnabled: true})
	defer db.Close()
	transport := &http.Transport{DialContext: (&net.Dialer{KeepAlive: 30 * time.Second}).DialContext, ForceAttemptHTTP2: true, MaxIdleConns: 100, MaxIdleConnsPerHost: 20, IdleConnTimeout: 90 * time.Second}
	defer transport.CloseIdleConnections()
	g := &gateway{instance: env("INSTANCE_ID", "gateway-1"), aead: key, coord: &coordinator{db: db, ttl: ttl}, journal: j, httpClient: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if err = g.restore(); err != nil {
		return fmt.Errorf("recover gateway snapshot: %w", err)
	}
	if v := g.view.Load(); v != nil {
		if err = j.emit(ackTopic, g.instance, g.ack(v.version)); err != nil {
			return fmt.Errorf("acknowledge restored configuration: %w", err)
		}
	}
	writer := &kafka.Writer{Addr: kafka.TCP(brokers...), Balancer: &kafka.Hash{}, RequiredAcks: kafka.RequireAll, MaxAttempts: 3, BatchSize: 1, WriteTimeout: 4 * time.Second, ReadTimeout: 4 * time.Second}
	defer writer.Close()
	signals, unsignal := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer unsignal()
	bg, stopBG := context.WithCancel(context.Background())
	defer stopBG()
	var wg sync.WaitGroup
	wg.Add(4)
	go func() { defer wg.Done(); g.consume(bg, brokers) }()
	go func() { defer wg.Done(); j.publish(bg, writer) }()
	go func() { defer wg.Done(); g.heartbeats(bg, heartbeatInterval) }()
	go func() { defer wg.Done(); j.retryTerminals(bg) }()
	requests, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	server := &http.Server{Addr: env("LISTEN_ADDR", ":8081"), Handler: g.handler(), ReadHeaderTimeout: 10 * time.Second, BaseContext: func(net.Listener) context.Context { return requests }}
	var active sync.WaitGroup
	handler := server.Handler
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		active.Add(1)
		defer active.Done()
		handler.ServeHTTP(w, r)
	})
	terminated := make(chan error, 1)
	go func() { terminated <- server.ListenAndServe() }()
	slog.Info("gateway listening", "instance_id", g.instance, "address", server.Addr)
	select {
	case err = <-terminated:
	case <-signals.Done():
		grace, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		err = server.Shutdown(grace)
		cancel()
	}
	cancelRequests()
	_ = server.Close()
	active.Wait()
	stopBG()
	wg.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func main() {
	if err := run(); err != nil {
		slog.Error("gateway stopped", "error", err)
		os.Exit(1)
	}
}
