package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	pb "relay/gateway/generated/gatewayv1"
)

func TestControlDeadlineAndOwnership(t *testing.T) {
	f := setup(t, mockHandler(), time.Second, 5)
	f.enable(t)
	base := metadata.AppendToOutgoingContext(context.Background(), controlTokenHeader, fixtureToken)
	_, err := f.control.ReadUsagePage(base, &pb.ReadUsagePageRequest{Limit: 1})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("missing deadline: %v", err)
	}
	long, stop := context.WithTimeout(base, time.Minute)
	defer stop()
	_, err = f.control.ReadUsagePage(long, &pb.ReadUsagePageRequest{Limit: 1})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("excessive deadline: %v", err)
	}
	ctx, cancel := rpcContext(fixtureToken)
	defer cancel()
	_, err = f.control.ReadUsagePage(ctx, &pb.ReadUsagePageRequest{After: -1, Limit: 1})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("negative cursor: %v", err)
	}
	changed := f.key
	changed.Version++
	changed.ProjectID = "foreign"
	f.syncKey(t, changed, codes.FailedPrecondition)
	duplicate := f.key
	duplicate.KeyID++
	f.syncKey(t, duplicate, codes.FailedPrecondition)
	f.syncModel(t, "relay-chat", modelState{false, 1}, codes.FailedPrecondition)

	locked, err := f.store.db.Begin(true)
	if err != nil {
		t.Fatal(err)
	}
	short, abort := context.WithTimeout(base, 80*time.Millisecond)
	defer abort()
	disabled := false
	_, err = f.control.ApplyModelState(short, &pb.ModelState{Alias: "relay-chat", Enabled: &disabled, Version: 8})
	if rollbackErr := locked.Rollback(); rollbackErr != nil {
		t.Fatal(rollbackErr)
	}
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("waiting writer returned %v", err)
	}
	// A later successful revision keeps the original value when an expired writer finally gets the lock.
	f.syncModel(t, "relay-chat", modelState{true, 2}, codes.OK)
	if _, enabled, err := f.store.authorize(fixtureKey, "relay-chat"); err != nil || !enabled {
		t.Fatalf("expired update applied: %v", err)
	}
}

func TestControlPreservesHistoricalJournalBytes(t *testing.T) {
	f := setup(t, mockHandler(), time.Second, 5)
	bad := []byte("{historical damage")
	good := []byte(`{"cursor":2,"requestId":"88bc604b-6290-4e68-89c7-6055b07df83c","upstreamCost":1.234567890123456789e-7,"futureEvidence":{"providerFlag":true},"rejectionReason":"RATE_LIMIT_UNAVAILABLE"}`)
	if err := f.store.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("usage"))
		if err := b.Put(numberKey(1), bad); err != nil {
			return err
		}
		return b.Put(numberKey(2), good)
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := rpcContext(fixtureToken)
	defer cancel()
	p, err := f.control.ReadUsagePage(ctx, &pb.ReadUsagePageRequest{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 2 || p.NextCursor != 2 {
		t.Fatalf("page of historical data: %v", p)
	}
	if p.Items[0].Cursor != 1 || !bytes.Equal(p.Items[0].RawPayload, bad) || !bytes.Equal(p.Items[1].RawPayload, good) {
		t.Fatal("raw journal bytes changed")
	}
	if p.Items[1].Metering.GetUpstreamCost() != "1.234567890123456789e-7" || p.Items[1].GetRejectionReason() != "RATE_LIMIT_UNAVAILABLE" {
		t.Fatal("typed historical evidence lost")
	}
}
