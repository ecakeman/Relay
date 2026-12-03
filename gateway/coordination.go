package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const limitKey = "relay:gateway:limits"

type coordinator struct {
	db  *redis.Client
	ttl time.Duration
}

// Every instance can install the same snapshot. A lagging instance cannot raise a
// limit or readmit a removed account after a newer version has been installed.
var installLimits = redis.NewScript(`
if tonumber(redis.call('HGET', KEYS[1], 'version') or '0') >= tonumber(ARGV[1]) then return 0 end
redis.call('DEL', KEYS[1]); redis.call('HSET',KEYS[1],'version',ARGV[1]);
for i=2,#ARGV,2 do redis.call('HSET',KEYS[1],ARGV[i],ARGV[i+1]) end
return 1`)

func (c *coordinator) install(ctx context.Context, view *catalog) error {
	args := []any{view.version}
	for _, a := range view.accounts {
		if a.Enabled {
			args = append(args, a.ID, a.Limit)
		}
	}
	return installLimits.Run(ctx, c.db, []string{limitKey}, args...).Err()
}

var acquireLease = redis.NewScript(`
if redis.call('HGET',KEYS[1],'version') ~= ARGV[1] then return -1 end
local lim=tonumber(redis.call('HGET',KEYS[1],ARGV[2]) or '0')
local t=redis.call('TIME'); local now=t[1]*1000+math.floor(t[2]/1000)
redis.call('ZREMRANGEBYSCORE',KEYS[2],'-inf',now)
local used=redis.call('ZCARD',KEYS[2]); if used>=lim then return 0 end
redis.call('ZADD',KEYS[2],now+ARGV[4],ARGV[3]); redis.call('PEXPIRE',KEYS[2],ARGV[4]*2); return used+1`)

var renewLease = redis.NewScript(`
local t=redis.call('TIME'); local now=t[1]*1000+math.floor(t[2]/1000)
local expires=redis.call('ZSCORE',KEYS[1],ARGV[1]); if not expires or tonumber(expires)<=now then return 0 end
redis.call('ZADD',KEYS[1],now+ARGV[2],ARGV[1]); redis.call('PEXPIRE',KEYS[1],ARGV[2]*2); return 1`)

type lease struct {
	coord   *coordinator
	key, id string
}

func (l lease) hold(ctx context.Context, cancel context.CancelCauseFunc) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(l.coord.ttl / 3)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				check, stop := context.WithTimeout(ctx, l.coord.ttl/3)
				n, err := renewLease.Run(check, l.coord.db, []string{l.key}, l.id, l.coord.ttl.Milliseconds()).Int()
				stop()
				if err != nil || n != 1 {
					cancel(errLeaseLost)
					return
				}
			}
		}
	}()
	return done
}

func (l lease) release(ctx context.Context) (int64, error) {
	// Removing our unique ID makes late and repeated releases harmless.
	if err := l.coord.db.ZRem(ctx, l.key, l.id).Err(); err != nil {
		return 0, err
	}
	return inUse.Run(ctx, l.coord.db, []string{l.key}).Int64()
}

var inUse = redis.NewScript(`local t=redis.call('TIME'); local now=t[1]*1000+math.floor(t[2]/1000); return redis.call('ZCOUNT',KEYS[1],'('..now,'+inf')`)
var errLeaseLost = errors.New("account lease lost")
var errNoCapacity = errors.New("no available account")
var errUnknownRef = errors.New("unknown response reference")
var errConfigLag = errors.New("configuration is catching up")

func accountLeaseKey(id string) string { return "relay:gateway:lease:" + id }
func stateKey(memberID, id string) string {
	return "relay:gateway:response:" + digest(memberID+"\x00"+id)
}
func affinityKey(memberID, model, session string) string {
	return "relay:gateway:session:" + digest(memberID+"\x00"+model+"\x00"+session)
}

func (c *coordinator) responseScope(ctx context.Context, memberID, id string) (string, error) {
	scope, err := c.db.Get(ctx, stateKey(memberID, id)).Result()
	if errors.Is(err, redis.Nil) || scope == "!ambiguous" {
		return "", errUnknownRef
	}
	return scope, err
}

var rememberResponse = redis.NewScript(`local old=redis.call('GET',KEYS[1]); if old and old~=ARGV[1] then redis.call('SET',KEYS[1],'!ambiguous','EX',ARGV[2]); return 0 end; redis.call('SET',KEYS[1],ARGV[1],'EX',ARGV[2]);return 1`)

func (c *coordinator) bindResponse(ctx context.Context, memberID, id, scope string) error {
	if id == "" {
		return nil
	}
	return rememberResponse.Run(ctx, c.db, []string{stateKey(memberID, id)}, scope, 30*24*60*60).Err()
}

type resourceHealth struct {
	Status string     `json:"status"`
	Score  float64    `json:"health"`
	Until  *time.Time `json:"cooldown_until,omitempty"`
}

func healthy() resourceHealth { return resourceHealth{Status: "healthy", Score: 1} }

// Credential rotation immediately starts a new account health observation. Other
// configuration edits retain a cooldown shared by every gateway.
func healthKey(kind string, r route) string {
	if kind == "account" {
		return "relay:gateway:health:account:" + r.account.ID + ":" + digest(r.account.SecretEnc)
	}
	return "relay:gateway:health:pool:" + r.pool.ID + ":" + digest(r.pool.BaseURL)
}

func (c *coordinator) readHealth(ctx context.Context, kind string, r route) (resourceHealth, error) {
	val, err := c.db.Get(ctx, healthKey(kind, r)).Result()
	if errors.Is(err, redis.Nil) {
		return healthy(), nil
	}
	if err != nil {
		return resourceHealth{}, err
	}
	switch val {
	case "unavailable":
		return resourceHealth{Status: val, Score: 0}, nil
	case "degraded":
		return resourceHealth{Status: val, Score: 0.45}, nil
	default:
		millis, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			return resourceHealth{}, errors.New("invalid health state")
		}
		until := time.UnixMilli(millis).UTC()
		return resourceHealth{Status: "cooldown", Until: &until}, nil
	}
}

type candidate struct {
	route  route
	weight float64
}

func (c *coordinator) choose(ctx context.Context, view *catalog, routes []route, memberID, publicModel, session, required string, capable func(mapping) bool) (route, lease, int64, error) {
	preferred := ""
	if session != "" {
		var err error
		preferred, err = c.db.Get(ctx, affinityKey(memberID, publicModel, session)).Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return route{}, lease{}, 0, err
		}
	}
	choices := make([]candidate, 0, len(routes))
	pools := map[string]resourceHealth{}
	for _, r := range routes {
		if (required != "" && required != r.scope) || !capable(r.mapping) {
			continue
		}
		ph, ok := pools[r.pool.ID]
		if !ok {
			var err error
			ph, err = c.readHealth(ctx, "pool", r)
			if err != nil {
				return route{}, lease{}, 0, err
			}
			pools[r.pool.ID] = ph
		}
		ah, err := c.readHealth(ctx, "account", r)
		if err != nil {
			return route{}, lease{}, 0, err
		}
		if ah.Score == 0 || ph.Score == 0 {
			continue
		}
		n, err := inUse.Run(ctx, c.db, []string{accountLeaseKey(r.account.ID)}).Int()
		if err != nil {
			return route{}, lease{}, 0, err
		}
		free := r.account.Limit - n
		if free < 1 {
			continue
		}
		w := float64(free) * ah.Score * ph.Score
		if r.account.ID == preferred {
			w *= 4
		}
		choices = append(choices, candidate{r, w})
	}
	for len(choices) > 0 {
		total := 0.
		for _, p := range choices {
			total += p.weight
		}
		draw := rand.Float64() * total
		selected := len(choices) - 1
		for i, x := range choices {
			draw -= x.weight
			if draw < 0 {
				selected = i
				break
			}
		}
		r := choices[selected].route
		choices = append(choices[:selected], choices[selected+1:]...)
		l := lease{c, accountLeaseKey(r.account.ID), uuid.NewString()}
		keys := []string{limitKey, l.key}
		args := []any{fmt.Sprint(view.version), r.account.ID, l.id, c.ttl.Milliseconds()}
		n, err := acquireLease.Run(ctx, c.db, keys, args...).Int64()
		if err == nil && n < 0 {
			if err = c.install(ctx, view); err == nil {
				n, err = acquireLease.Run(ctx, c.db, keys, args...).Int64()
			}
		}
		if err != nil {
			return route{}, lease{}, 0, err
		}
		if n < 0 {
			return route{}, lease{}, 0, errConfigLag
		}
		if n == 0 {
			continue
		}
		return r, l, n, nil
	}
	return route{}, lease{}, 0, errNoCapacity
}
