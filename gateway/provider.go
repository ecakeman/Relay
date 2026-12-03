package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"

	"github.com/maximhq/bifrost/core/providers/anthropic"
	"github.com/maximhq/bifrost/core/providers/openai"
	utils "github.com/maximhq/bifrost/core/providers/utils"
	"github.com/maximhq/bifrost/core/schemas"
)

type chatInput struct {
	Model         string            `json:"model"`
	Messages      []json.RawMessage `json:"messages"`
	Stream        bool              `json:"stream"`
	StreamOptions struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}
type channel struct {
	name, base, key string
	client          *http.Client
}
type outcome struct {
	usage
	model           string
	response        json.RawMessage
	code            int
	upstreamStatus  int
	message         string
	failedToConnect bool
	retryAfter      time.Duration
}
type emitFunc func(json.RawMessage) error
type streamCallbacks struct {
	emit       emitFunc
	checkpoint func(usage, string, bool) error
}
type provider interface {
	call(context.Context, route, chatInput, []byte, streamCallbacks) outcome
}

type wireUsage struct {
	Prompt      *int64          `json:"prompt_tokens"`
	Completion  *int64          `json:"completion_tokens"`
	Total       *int64          `json:"total_tokens"`
	Input       *int64          `json:"input_tokens"`
	Output      *int64          `json:"output_tokens"`
	CacheRead   *int64          `json:"cache_read_input_tokens"`
	CacheCreate *int64          `json:"cache_creation_input_tokens"`
	Cost        json.RawMessage `json:"cost"`
}

func known(value *int64) *int64 {
	if value == nil || *value < 0 {
		return nil
	}
	return value
}
func addCount(a, b *int64) *int64 {
	if a == nil || b == nil || *a > math.MaxInt64-*b {
		return nil
	}
	n := *a + *b
	return &n
}
func (u *usage) observe(w *wireUsage, protocol string) {
	if w == nil {
		return
	}
	input, output := known(w.Prompt), known(w.Completion)
	if protocol == "anthropic" {
		input, output = known(w.Input), known(w.Output)
		for _, extra := range []*int64{w.CacheRead, w.CacheCreate} {
			if e := known(extra); e != nil {
				input = addCount(input, e)
			}
		}
	}
	// Stream counts are cumulative, including the input in Anthropic's initial event.
	if input != nil && (u.Input == nil || *input > *u.Input) {
		u.Input = input
	}
	if output != nil && (u.Output == nil || *output > *u.Output) {
		u.Output = output
	}
	if v := known(w.Total); v != nil && (u.reportedTotal == nil || *v > *u.reportedTotal) {
		u.reportedTotal = v
	}
	sum := addCount(u.Input, u.Output)
	u.Total = u.reportedTotal
	if u.Total == nil {
		u.Total = sum
	}
	if len(w.Cost) > 0 {
		var n json.Number
		if w.Cost[0] == '{' {
			var c struct {
				Total *json.Number `json:"total_cost"`
			}
			if json.Unmarshal(w.Cost, &c) == nil && c.Total != nil {
				n = *c.Total
			}
		} else if w.Cost[0] != '"' {
			_ = json.Unmarshal(w.Cost, &n)
		}
		if n != "" && !strings.HasPrefix(n.String(), "-") {
			u.Cost = &n
		}
	}
	switch {
	case sum != nil && *sum == *u.Total:
		u.Source = "REPORTED"
	case u.Input != nil || u.Output != nil || u.Total != nil:
		u.Source = "PARTIAL"
	default:
		u.Source = "MISSING"
	}
}

var errSizeLimit = errors.New("exceeds size limit")

func limited(reader io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(reader, max+1))
	if int64(len(b)) > max {
		return nil, errSizeLimit
	}
	return b, err
}

func (ch *channel) request(ctx *schemas.BifrostContext, route route, in chatInput, data []byte) (*http.Request, error) {
	endpoint := "/v1/chat/completions"
	var payload []byte
	var err error
	if ch.name == "openai" {
		var body map[string]json.RawMessage
		if err = json.Unmarshal(data, &body); err != nil {
			return nil, err
		}
		body["model"], _ = json.Marshal(route.Model)
		delete(body, "fallbacks")
		delete(body, "provider")
		if in.Stream {
			var options map[string]json.RawMessage
			_ = json.Unmarshal(body["stream_options"], &options)
			if options == nil {
				options = make(map[string]json.RawMessage)
			}
			options["include_usage"] = json.RawMessage("true")
			body["stream_options"], _ = json.Marshal(options)
		}
		payload, err = json.Marshal(body)
	} else {
		endpoint = "/v1/messages"
		var input openai.OpenAIChatRequest
		if err = json.Unmarshal(data, &input); err != nil {
			return nil, err
		}
		input.Model = route.Model
		canonical := input.ToBifrostChatRequest(ctx)
		canonical.Model = route.Model
		canonical.Provider = schemas.Anthropic
		out, e := anthropic.ToAnthropicChatRequest(ctx, canonical)
		if e != nil {
			return nil, e
		}
		out.Stream = &in.Stream
		payload, err = json.Marshal(out)
	}
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ch.base+endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	// A billable POST must not be replayed by the HTTP transport.
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	if in.Stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	if ch.name == "anthropic" {
		req.Header.Set("x-api-key", ch.key)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+ch.key)
	}
	return req, nil
}

type upstreamConnectTrace struct {
	requested   atomic.Bool
	mayHaveSent atomic.Bool
	tlsError    atomic.Pointer[error]
}

func (t *upstreamConnectTrace) hooks() *httptrace.ClientTrace {
	markUsed := func() { t.mayHaveSent.Store(true) }
	return &httptrace.ClientTrace{
		GetConn:              func(string) { t.requested.Store(true) },
		GotConn:              func(httptrace.GotConnInfo) { markUsed() },
		WroteHeaders:         markUsed,
		WroteRequest:         func(httptrace.WroteRequestInfo) { markUsed() },
		GotFirstResponseByte: markUsed,
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err != nil {
				t.tlsError.Store(&err)
			}
		},
	}
}

func (t *upstreamConnectTrace) failedBeforeDispatch(err error) bool {
	// A reused connection may have sent the request even when no response came back.
	if !t.requested.Load() || t.mayHaveSent.Load() {
		return false
	}
	var dns *net.DNSError
	var op *net.OpError
	if errors.As(err, &dns) || errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	// A detached connection attempt can finish after the request. Match the actual error.
	handshake := t.tlsError.Load()
	return handshake != nil && errors.Is(err, *handshake)
}

func (ch *channel) call(parent context.Context, route route, in chatInput, data []byte, stream streamCallbacks) outcome {
	o := outcome{usage: usage{Source: "MISSING"}, model: route.Model}
	ctx, cancel := schemas.NewBifrostContextWithCancel(parent)
	defer cancel()
	req, err := ch.request(ctx, route, in, data)
	if err != nil {
		o.code = 400
		o.message = "unsupported chat request for upstream protocol"
		return o
	}
	var trace upstreamConnectTrace
	resp, err := ch.client.Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace.hooks())))
	if err != nil {
		o.code = 502
		o.message = "upstream connection failed"
		o.failedToConnect = resp == nil && parent.Err() == nil && trace.failedBeforeDispatch(err)
		return o
	}
	defer resp.Body.Close()
	o.upstreamStatus = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		o.code = resp.StatusCode
		if o.code < 400 {
			o.code = 502
		}
		o.message = fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode)
		o.observeErrorBody(resp.Body, ch.name)
		return o
	}
	if in.Stream {
		if !strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
			o.code = 502
			o.message = "upstream returned a non-SSE stream"
			return o
		}
		ch.stream(ctx, resp.Body, in, &o, stream)
		return o
	}
	b, err := limited(resp.Body, 16<<20)
	if err != nil {
		o.code = 502
		o.message = "could not read upstream response"
		return o
	}
	var envelope struct {
		Model   string            `json:"model"`
		Usage   *wireUsage        `json:"usage"`
		Error   json.RawMessage   `json:"error"`
		Choices []json.RawMessage `json:"choices"`
		Type    string            `json:"type"`
	}
	if json.Unmarshal(b, &envelope) != nil {
		o.code = 502
		o.message = "invalid upstream JSON"
		return o
	}
	o.observe(envelope.Usage, ch.name)
	if envelope.Model != "" {
		o.model = envelope.Model
	}
	if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
		o.code = 502
		o.message = "upstream reported an error"
		return o
	}
	if ch.name == "anthropic" {
		var upstream anthropic.AnthropicMessageResponse
		if envelope.Type != "message" || json.Unmarshal(b, &upstream) != nil {
			o.code = 502
			o.message = "invalid upstream message"
			return o
		}
		converted := upstream.ToBifrostChatResponse(ctx)
		b, err = json.Marshal(converted.WithPreservedUsage())
	} else if len(envelope.Choices) == 0 {
		o.code = 502
		o.message = "upstream omitted completion choices"
		return o
	}
	if err == nil {
		o.response, err = publicBody(b, in.Model)
	}
	if err != nil {
		o.code = 502
		o.message = "could not convert upstream response"
		return o
	}
	o.code = 200
	return o
}

// An error envelope can break after a complete usage field has already arrived.
func (o *outcome) observeErrorBody(body io.Reader, protocol string) {
	data, _ := io.ReadAll(io.LimitReader(body, 1<<20))
	var envelope struct {
		Usage *wireUsage `json:"usage"`
	}
	if json.Unmarshal(data, &envelope) == nil {
		o.observe(envelope.Usage, protocol)
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return
		}
		if key == "usage" {
			o.observe(delimitedUsage(decoder, data), protocol)
			return
		}
		var ignored json.RawMessage
		if decoder.Decode(&ignored) != nil {
			return
		}
	}
}

// Decode through the last member with an observed JSON delimiter. A numeric
// suffix at EOF could be only the first digits of the actual count or cost.
func delimitedUsage(decoder *json.Decoder, data []byte) *wireUsage {
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	start := decoder.InputOffset() - 1
	end := start + 1
	for decoder.More() {
		if _, err := decoder.Token(); err != nil {
			break
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			break
		}
		position := decoder.InputOffset()
		suffix := bytes.TrimLeft(data[position:], " \t\r\n")
		if len(suffix) == 0 || suffix[0] != ',' && suffix[0] != '}' {
			break
		}
		end = position
	}
	var usage wireUsage
	fields := append(bytes.Clone(data[start:end]), '}')
	_ = json.Unmarshal(fields, &usage)
	return &usage
}

func publicBody(b []byte, alias string) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, errors.New("empty frame")
	}
	fields["model"], _ = json.Marshal(alias)
	delete(fields, "extra_fields")
	return json.Marshal(fields)
}

func (ch *channel) stream(ctx *schemas.BifrostContext, body io.Reader, in chatInput, o *outcome, sink streamCallbacks) {
	var openReader utils.SSEDataReader
	var next func() ([]byte, error)
	if ch.name == "anthropic" {
		reader := utils.GetSSEEventReader(ctx, body)
		next = func() ([]byte, error) { _, data, err := reader.ReadEvent(); return data, err }
	} else {
		openReader = utils.GetSSEDataReader(ctx, body)
		next = openReader.ReadDataLine
	}
	state := anthropic.NewAnthropicStreamState()
	var id string
	created := int(time.Now().Unix())
	finished := false
	failed := func(text string) {
		o.code = 502
		o.message = text
		if o.Source == "REPORTED" && !finished {
			o.Source = "PARTIAL"
		}
	}
	for {
		b, err := next()
		if err != nil {
			if errors.Is(err, io.EOF) && openReader != nil && (utils.SSEStreamEndedOnMarker(openReader) || finished) {
				o.code = 200
				return
			}
			failed("upstream stream interrupted")
			return
		}
		if len(b) == 0 {
			continue
		}
		var wire struct {
			Type    string          `json:"type"`
			Model   string          `json:"model"`
			Error   json.RawMessage `json:"error"`
			Usage   *wireUsage      `json:"usage"`
			Choices []struct {
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Message *struct {
				ID, Model string
				Usage     *wireUsage `json:"usage"`
			} `json:"message"`
		}
		if err = json.Unmarshal(b, &wire); err != nil {
			failed("invalid upstream stream frame")
			return
		}
		if wire.Model != "" {
			o.model = wire.Model
		}
		o.observe(wire.Usage, ch.name)
		if wire.Message != nil {
			id = wire.Message.ID
			if wire.Message.Model != "" {
				o.model = wire.Message.Model
			}
			o.observe(wire.Message.Usage, ch.name)
		}
		if wire.Usage != nil || wire.Message != nil && wire.Message.Usage != nil {
			// Usage-only OpenAI frames and Anthropic message_delta carry trailing totals.
			terminalUsage := finished || (ch.name == "openai" && len(wire.Choices) == 0) || wire.Type == "message_delta"
			if err := sink.checkpoint(o.usage, o.model, terminalUsage); err != nil {
				failed(journalUnavailable)
				o.code = http.StatusServiceUnavailable
				return
			}
		}
		if wire.Type == "error" || len(wire.Error) > 0 && string(wire.Error) != "null" {
			failed("upstream stream reported an error")
			return
		}
		if ch.name == "anthropic" {
			var event anthropic.AnthropicStreamEvent
			if json.Unmarshal(b, &event) != nil {
				failed("invalid upstream messages event")
				return
			}
			chunk, failure, last := event.ToBifrostChatCompletionStream(ctx, "", state)
			if failure != nil {
				failed("upstream message stream failed")
				return
			}
			if last {
				finished = true
				if in.StreamOptions.IncludeUsage && (o.Input != nil || o.Output != nil || o.Total != nil) {
					frame, _ := json.Marshal(map[string]any{"id": id, "model": in.Model, "object": "chat.completion.chunk", "created": created, "choices": []any{}, "usage": map[string]any{"prompt_tokens": o.Input, "completion_tokens": o.Output, "total_tokens": o.Total}})
					if sink.emit(frame) != nil {
						failed("client stream write failed")
						return
					}
				}
				o.code = 200
				return
			}
			if chunk == nil {
				continue
			}
			chunk.ID = id
			chunk.Created = created
			chunk.Usage = nil
			b, err = json.Marshal(chunk)
		} else {
			for _, c := range wire.Choices {
				if c.FinishReason != nil && *c.FinishReason != "" {
					finished = true
				}
			}
			if wire.Usage != nil && !in.StreamOptions.IncludeUsage {
				if len(wire.Choices) == 0 {
					continue
				}
				var f map[string]json.RawMessage
				_ = json.Unmarshal(b, &f)
				delete(f, "usage")
				b, err = json.Marshal(f)
			}
		}
		if err == nil {
			b, err = publicBody(b, in.Model)
		}
		if err != nil {
			failed("could not convert stream frame")
			return
		}
		if err = sink.emit(b); err != nil {
			failed("client stream write failed")
			return
		}
	}
}
