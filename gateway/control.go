package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
	pb "relay/gateway/generated/gatewayv1"
)

const controlTokenHeader = "x-internal-token"

type gatewayControl struct {
	pb.UnimplementedGatewayControlServer
	db *store
}

func newControlServer(db *store, token, certFile, keyFile string) (*grpc.Server, error) {
	if token == "" {
		return nil, errors.New("internal token is required")
	}
	if (certFile == "") != (keyFile == "") {
		return nil, errors.New("both gateway gRPC certificate and key are required for TLS")
	}
	opts := []grpc.ServerOption{grpc.UnaryInterceptor(authenticateControl(token)), grpc.MaxRecvMsgSize(16 << 10)}
	if certFile != "" {
		creds, err := credentials.NewServerTLSFromFile(certFile, keyFile)
		if err != nil {
			return nil, err
		}
		opts = append(opts, grpc.Creds(creds))
	}
	svc := grpc.NewServer(opts...)
	pb.RegisterGatewayControlServer(svc, &gatewayControl{db: db})
	return svc, nil
}

func authenticateControl(token string) grpc.UnaryServerInterceptor {
	expected := sha256.Sum256([]byte(token))
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handle grpc.UnaryHandler) (any, error) {
		values := metadata.ValueFromIncomingContext(ctx, controlTokenHeader)
		if len(values) != 1 {
			return nil, status.Error(codes.Unauthenticated, "service credential required")
		}
		provided := sha256.Sum256([]byte(values[0]))
		if subtle.ConstantTimeCompare(expected[:], provided[:]) != 1 {
			return nil, status.Error(codes.Unauthenticated, "service credential invalid")
		}
		deadline, ok := ctx.Deadline()
		if !ok {
			return nil, status.Error(codes.InvalidArgument, "RPC deadline required")
		}
		const maxControlDuration = 10 * time.Second
		if time.Until(deadline) > maxControlDuration {
			return nil, status.Error(codes.InvalidArgument, "RPC deadline exceeds 10 seconds")
		}
		if err := ctx.Err(); err != nil {
			return nil, status.FromContextError(err).Err()
		}
		return handle(ctx, req)
	}
}

func (g *gatewayControl) ApplyKeyState(ctx context.Context, key *pb.KeyState) (*emptypb.Empty, error) {
	if key.KeyId < 1 || key.UserId < 1 || key.ProjectId == "" || len(key.ProjectId) > 128 || key.Version < 1 || key.Enabled == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid key revision")
	}
	digest, err := hex.DecodeString(key.KeyHash)
	if err != nil || len(digest) != sha256.Size {
		return nil, status.Error(codes.InvalidArgument, "invalid key hash")
	}
	return syncStatus(g.db.syncKey(ctx, keyState{KeyID: key.KeyId, UserID: key.UserId, ProjectID: key.ProjectId,
		KeyHash: key.KeyHash, Enabled: key.GetEnabled(), Version: key.Version}))
}

func (g *gatewayControl) ApplyModelState(ctx context.Context, model *pb.ModelState) (*emptypb.Empty, error) {
	if !identifier.MatchString(model.Alias) || model.Enabled == nil || model.Version < 1 {
		return nil, status.Error(codes.InvalidArgument, "invalid model revision")
	}
	return syncStatus(g.db.syncModel(ctx, model.Alias, modelState{model.GetEnabled(), model.Version}))
}

func syncStatus(err error) (*emptypb.Empty, error) {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return nil, status.FromContextError(err).Err()
	case errors.Is(err, errConflict):
		return nil, status.Error(codes.FailedPrecondition, "revision conflicts with current state")
	case err != nil:
		return nil, status.Error(codes.Unavailable, "gateway state unavailable")
	default:
		return &emptypb.Empty{}, nil
	}
}

func (g *gatewayControl) ReadUsagePage(ctx context.Context, req *pb.ReadUsagePageRequest) (*pb.UsagePage, error) {
	if req.After < 0 || req.Limit < 1 || req.Limit > 1000 {
		return nil, status.Error(codes.InvalidArgument, "after must be nonnegative and limit must be 1 to 1000")
	}
	page, err := g.db.page(req.After, int(req.Limit))
	if err != nil {
		return nil, status.Error(codes.Unavailable, "usage journal unavailable")
	}
	result := &pb.UsagePage{NextCursor: page.NextCursor, Items: make([]*pb.UsageRecord, 0, len(page.Items))}
	for i := range page.Items {
		if err := ctx.Err(); err != nil {
			return nil, status.FromContextError(err).Err()
		}
		result.Items = append(result.Items, usageRecordProto(&page.Items[i]))
	}
	return result, nil
}

func timestamp(value time.Time) *timestamppb.Timestamp {
	if value.IsZero() {
		return nil
	}
	return timestamppb.New(value)
}

func meteringProto(u usage) *pb.Metering {
	out := &pb.Metering{InputTokens: u.Input, OutputTokens: u.Output, TotalTokens: u.Total, UsageStatus: u.Source}
	if u.Cost != nil {
		text := u.Cost.String()
		out.UpstreamCost = &text
	}
	return out
}

func usageRecordProto(r *record) *pb.UsageRecord {
	out := &pb.UsageRecord{Cursor: r.Cursor, RequestId: r.RequestID, UserId: r.UserID, KeyId: r.KeyID,
		ProjectId: r.ProjectID, Model: r.Model, Provider: r.Provider, UpstreamModel: r.UpstreamModel,
		StartedAt: timestamp(r.Started), EndedAt: timestamp(r.Ended), Status: r.Status, HttpStatus: int32(r.Code),
		Metering: meteringProto(r.usage), DurationMs: r.Duration, Error: r.Error, RawPayload: r.journalRaw}
	if r.RejectionReason != "" {
		out.RejectionReason = &r.RejectionReason
	}
	for _, a := range r.Attempts {
		attempt := &pb.UpstreamAttempt{Provider: a.Provider, UpstreamModel: a.Model, StartedAt: timestamp(a.Started),
			HttpStatus: int32(a.Code), Error: a.Error, Metering: meteringProto(a.usage)}
		if a.Ended != nil {
			attempt.EndedAt = timestamp(*a.Ended)
		}
		out.Attempts = append(out.Attempts, attempt)
	}
	return out
}
