package main

import (
	"time"

	"github.com/google/uuid"
)

const configTopic = "relay.config"

const eventTopic = "relay.runtime-events"

const ackTopic = "relay.config-ack"

type envelope struct {
	Schema   int    `json:"schema_version"`
	EventID  string `json:"event_id"`
	Kind     string `json:"kind"`
	Instance string `json:"instance_id"`
}

func eventHeader(kind, instance string) envelope {
	return envelope{1, uuid.NewString(), kind, instance}
}

type nativeResult struct {
	HTTPStatus   int            `json:"http_status,omitempty"`
	RequestID    string         `json:"request_id,omitempty"`
	Usage        map[string]any `json:"usage,omitempty"`
	Error        map[string]any `json:"error,omitempty"`
	FinishReason string         `json:"finish_reason,omitempty"`
}

type requestRecord struct {
	envelope
	RequestID     string       `json:"request_id"`
	MemberID      string       `json:"member_id"`
	KeyID         string       `json:"key_id"`
	ModelID       string       `json:"model_id,omitempty"`
	ModelName     string       `json:"model_name,omitempty"`
	PoolID        string       `json:"pool_id,omitempty"`
	AccountID     string       `json:"account_id,omitempty"`
	OwnerID       string       `json:"owner_id,omitempty"`
	Protocol      string       `json:"protocol"`
	Operation     string       `json:"operation"`
	Status        string       `json:"status"`
	ErrorClass    string       `json:"error_class,omitempty"`
	Started       time.Time    `json:"started_at"`
	Finished      time.Time    `json:"finished_at"`
	Latency       int64        `json:"latency_ms"`
	HTTPStatus    int          `json:"http_status"`
	ConfigVersion int64        `json:"config_version"`
	Native        nativeResult `json:"native"`
}

func (r *requestRecord) complete(status, class string, code int) {
	r.Status = status
	r.ErrorClass = class
	r.HTTPStatus = code
	r.Finished = time.Now().UTC()
	r.Latency = max(int64(0), r.Finished.Sub(r.Started).Milliseconds())
}

type configAck struct {
	envelope
	bootIdentity
	Version  int64     `json:"version"`
	Status   string    `json:"status"`
	Observed time.Time `json:"observed_at"`
	Error    string    `json:"error,omitempty"`
}

type bootIdentity struct {
	BootID        string    `json:"boot_id"`
	BootStartedAt time.Time `json:"boot_started_at"`
}

type heartbeat struct {
	envelope
	bootIdentity
	Version  int64     `json:"config_version"`
	Observed time.Time `json:"observed_at"`
}

type observation struct {
	envelope
	ResourceType string     `json:"resource_type"`
	ResourceID   string     `json:"resource_id"`
	Status       string     `json:"status"`
	Health       float64    `json:"health"`
	Current      *int64     `json:"current_concurrency,omitempty"`
	Until        *time.Time `json:"cooldown_until,omitempty"`
	Observed     time.Time  `json:"observed_at"`
}
