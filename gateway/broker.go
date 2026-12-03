package main

import (
	"context"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/segmentio/kafka-go"
)

type gateway struct {
	instance   string
	aead       cipher.AEAD
	view       atomic.Pointer[catalog]
	coord      *coordinator
	journal    *journal
	httpClient upstreamClient
}

func (g *gateway) apply(ctx context.Context, data []byte, offset int64) error {
	var s snapshot
	var decodeErr error
	if len(data) > 900<<10 {
		var header struct {
			Version int64 `json:"version"`
		}
		_ = json.Unmarshal(data, &header)
		s.Version = header.Version
		decodeErr = errors.New("snapshot exceeds 900 KiB")
	} else if json.Unmarshal(data, &s) != nil {
		decodeErr = errors.New("invalid snapshot JSON")
	}
	ack := g.ack(s.Version)
	if decodeErr == nil && s.Schema == 1 && s.Kind == "snapshot" && s.Version > 0 {
		if old := g.view.Load(); old != nil {
			if s.Version < old.version {
				return nil
			}
			if s.Version == old.version {
				return g.journal.emit(ackTopic, g.instance, ack)
			}
		}
	}
	var compiled *catalog
	var err error
	if decodeErr != nil {
		err = decodeErr
	} else {
		compiled, err = s.compile(g.aead)
	}
	if err != nil {
		ack.Status = "rejected"
		ack.Error = err.Error()
		slog.Warn("configuration rejected", "version", s.Version, "reason", ack.Error)
		return g.journal.reject(offset, data, ack)
	}
	if err := g.coord.install(ctx, compiled); err != nil {
		return err
	}
	if err := g.journal.saveConfig(data); err != nil {
		return err
	}
	g.view.Store(compiled)
	return g.journal.emit(ackTopic, g.instance, ack)
}

func (g *gateway) restore() error {
	data, err := g.journal.snapshot()
	if err != nil || len(data) == 0 {
		return err
	}
	var s snapshot
	if err = json.Unmarshal(data, &s); err != nil {
		return err
	}
	if err = g.upgradeCachedHeaders(&s); err != nil {
		return err
	}
	c, err := s.compile(g.aead)
	if err != nil {
		return err
	}
	g.view.Store(c)
	return nil
}

func pause(ctx context.Context, delay time.Duration) bool {
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// The config topic has one compacted partition and one snapshot key. Direct
// partition readers broadcast to every instance and need no consumer groups.
// A cold reader starts at the newest complete snapshot, then tails successors.
func (g *gateway) consume(ctx context.Context, brokers []string) {
	for ctx.Err() == nil {
		start, err := latestConfigOffset(ctx, brokers)
		if err != nil {
			if pause(ctx, time.Second) {
				continue
			}
			return
		}
		r := kafka.NewReader(kafka.ReaderConfig{Brokers: brokers, Topic: configTopic, Partition: 0, MinBytes: 1, MaxBytes: 16 << 20, MaxWait: 300 * time.Millisecond, ReadBackoffMin: 100 * time.Millisecond, ReadBackoffMax: time.Second})
		if err = r.SetOffset(start); err != nil {
			r.Close()
			return
		}
		for ctx.Err() == nil {
			msg, err := r.ReadMessage(ctx)
			if err != nil {
				break
			}
			for {
				if err := g.apply(ctx, msg.Value, msg.Offset); err == nil {
					break
				}
				if !pause(ctx, time.Second) {
					break
				}
			}
		}
		r.Close()
		if !pause(ctx, 500*time.Millisecond) {
			return
		}
	}
}

func latestConfigOffset(ctx context.Context, brokers []string) (int64, error) {
	var lastErr error
	for _, addr := range brokers {
		child, cancel := context.WithTimeout(ctx, 3*time.Second)
		conn, err := kafka.DialLeader(child, "tcp", addr, configTopic, 0)
		if err == nil {
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			first, last, e := conn.ReadOffsets()
			conn.Close()
			cancel()
			if e == nil {
				return max(first, last-1), nil
			}
			lastErr = e
			continue
		}
		cancel()
		lastErr = err
	}
	return 0, lastErr
}

type messageProducer interface {
	WriteMessages(context.Context, ...kafka.Message) error
}

func (g *gateway) ack(version int64) configAck {
	return configAck{envelope: eventHeader("config_ack", g.instance), bootIdentity: g.journal.boot, Version: version, Status: "applied", Observed: time.Now().UTC()}
}
func (g *gateway) heartbeats(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for ctx.Err() == nil {
		var version int64
		if v := g.view.Load(); v != nil {
			version = v.version
		}
		evt := heartbeat{envelope: eventHeader("gateway_heartbeat", g.instance), bootIdentity: g.journal.boot, Version: version, Observed: time.Now().UTC()}
		if err := g.journal.emit(eventTopic, g.instance, evt); err != nil {
			slog.Error("heartbeat unavailable", "instance_id", g.instance)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (j *journal) publish(ctx context.Context, writer messageProducer) {
	for ctx.Err() == nil {
		id, msg, err := j.next()
		if err == nil && id == nil {
			select {
			case <-ctx.Done():
				return
			case <-j.wake:
			case <-time.After(time.Second):
			}
			continue
		}
		if err == nil {
			deadline, cancel := context.WithTimeout(ctx, 6*time.Second)
			err = writer.WriteMessages(deadline, kafka.Message{Topic: msg.Topic, Key: []byte(msg.Key), Value: msg.Body})
			cancel()
			if err == nil {
				err = j.sent(id)
			}
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("event delivery pending", "topic", msg.Topic)
			if !pause(ctx, time.Second) {
				return
			}
		}
	}
}
