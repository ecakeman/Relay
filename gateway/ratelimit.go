package main

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

type RateDecision struct {
	Allowed    bool
	RetryAfter time.Duration
}

type RateLimiter interface {
	Allow(context.Context, int64) (RateDecision, error)
	Ping(context.Context) error
}

type redisRateLimiter struct {
	client  *redis.Client
	limit   int
	timeout time.Duration
	window  time.Duration
}

func newRedisRateLimiter(addr string, limit int, timeout time.Duration) *redisRateLimiter {
	client := redis.NewClient(&redis.Options{
		Addr: addr, DialTimeout: timeout, ReadTimeout: timeout, WriteTimeout: timeout,
		PoolTimeout: timeout, ContextTimeoutEnabled: true, DialerRetries: 1,
		// A command whose reply was lost may already have consumed a permit.
		MaxRetries: -1,
	})
	return &redisRateLimiter{client: client, limit: limit, timeout: timeout, window: time.Minute}
}

// The caller supplies the key for its estimated window. Redis checks its own
// clock before touching the key, so skewed gateways still use the same window.
var allowWindow = redis.NewScript(`
local clock = redis.call('TIME')
local now = tonumber(clock[1]) * 1000 + math.floor(tonumber(clock[2]) / 1000)
local width = tonumber(ARGV[1])
local window = math.floor(now / width)
if window ~= tonumber(ARGV[2]) then
    return {-1, window}
end
local reset = (window + 1) * width
local count = tonumber(redis.call('GET', KEYS[1]) or '0')
if count >= tonumber(ARGV[3]) then
    return {0, reset - now}
end
if redis.call('INCR', KEYS[1]) == 1 then
    redis.call('PEXPIREAT', KEYS[1], reset)
end
return {1, 0}
`)

func (l *redisRateLimiter) Allow(parent context.Context, keyID int64) (RateDecision, error) {
	ctx, cancel := context.WithTimeout(parent, l.timeout)
	defer cancel()
	width := l.window.Milliseconds()
	window := time.Now().UnixMilli() / width
	for {
		key := "relay:rate:{" + strconv.FormatInt(keyID, 10) + "}:" + strconv.FormatInt(window, 10)
		values, err := allowWindow.Run(ctx, l.client, []string{key}, width, window, l.limit).Int64Slice()
		if err != nil {
			return RateDecision{}, err
		}
		if len(values) != 2 {
			return RateDecision{}, errors.New("invalid Redis rate decision")
		}
		switch values[0] {
		case -1:
			// No permit was touched in the stale window. Repeat with Redis time.
			window = values[1]
		case 0:
			return RateDecision{RetryAfter: time.Duration(values[1]) * time.Millisecond}, nil
		case 1:
			return RateDecision{Allowed: true}, nil
		default:
			return RateDecision{}, errors.New("invalid Redis rate decision")
		}
	}
}

func (l *redisRateLimiter) Ping(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, l.timeout)
	defer cancel()
	return l.client.Ping(ctx).Err()
}
