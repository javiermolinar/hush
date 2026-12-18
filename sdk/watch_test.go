package sdk

import (
	"bufio"
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

func TestWatchRetriesReconnectDeadline(t *testing.T) {
	for _, tc := range []struct {
		name, generation, expectedEpoch string
		closeBeforeRetry                bool
	}{
		{name: "same-store", generation: fixtureGeneration},
		{name: "client-closed", generation: fixtureGeneration, closeBeforeRetry: true},
		{name: "restored-store", generation: "50585983-c167-459d-9c4b-492d3da95286"},
		{name: "pinned-epoch", generation: fixtureGeneration, expectedEpoch: "old-boot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				life, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				drop := make(chan struct{})
				dials := 0
				client := NewClient("fixture", ClientOptions{ExpectedEpoch: tc.expectedEpoch, DialUnix: func(ctx context.Context, _ string) (net.Conn, error) {
					dials++
					if dials == 2 {
						// The replacement is not ready before the reconnect attempt expires.
						<-ctx.Done()
						return nil, ctx.Err()
					}
					if dials > 3 {
						t.Error("unexpected extra dial")
						return nil, ErrProtocol
					}
					epoch, generation := "old-boot", fixtureGeneration
					if dials == 3 {
						epoch, generation = "new-boot", tc.generation
					}
					wire, peer := net.Pipe()
					go func() {
						defer peer.Close()
						r := bufio.NewReader(peer)
						if !storeGreeting(t, peer, r, epoch, map[string]string{"storeId": fixtureStoreID, "generation": generation}, nil) {
							return
						}
						q, err := readReq(r)
						if epoch == "new-boot" && (generation != fixtureGeneration || tc.expectedEpoch != "") {
							if err == nil {
								t.Errorf("sent %s to a replacement that failed continuity verification", q.Method)
							}
							return
						}
						if err != nil || q.Method != "subscribe" || q.Params["threadId"] != "1" {
							t.Errorf("subscribe: %+v, %v", q, err)
							return
						}
						reply(peer, q, Snapshot{SubscriptionID: "feed-" + epoch, Epoch: epoch, State: stateFor("1")})
						if epoch == "old-boot" {
							select {
							case <-drop:
							case <-life.Done():
							}
							return
						}
						_, _ = readReq(r) // wait for cancellation
					}()
					return wire, nil
				}})
				defer client.Close()
				updates := client.Watch(life, "1", Window{})
				receive(t, life, updates, func(u StateUpdate) bool { return u.Snapshot.Epoch == "old-boot" })
				close(drop)
				receive(t, life, updates, func(u StateUpdate) bool { return errors.Is(u.Err, context.DeadlineExceeded) })
				wantDials := 3
				switch {
				case tc.closeBeforeRetry:
					client.Close()
					wantDials = 2
				case tc.generation == fixtureGeneration && tc.expectedEpoch == "":
					receive(t, life, updates, func(u StateUpdate) bool { return u.Snapshot.Epoch == "new-boot" })
					cancel()
				default:
					receive(t, life, updates, func(u StateUpdate) bool { return errors.Is(u.Err, ErrStoreChanged) })
				}
				if u, ok := <-updates; ok {
					t.Fatalf("watch should close, got %+v", u)
				}
				if dials != wantDials {
					t.Fatalf("watch made %d dials, want %d", dials, wantDials)
				}
			})
		})
	}
}

func TestWatchStopsAtCallerDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		dials := 0
		client := NewClient("fixture", ClientOptions{DialUnix: func(ctx context.Context, _ string) (net.Conn, error) {
			dials++
			<-ctx.Done()
			return nil, ctx.Err()
		}})
		defer client.Close()
		if u, ok := <-client.Watch(ctx, "1", Window{}); ok {
			t.Fatalf("watch should close at its caller deadline, got %+v", u)
		}
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) || dials != 1 {
			t.Fatalf("watch should stop on its first deadline: context=%v dials=%d", ctx.Err(), dials)
		}
	})
}
