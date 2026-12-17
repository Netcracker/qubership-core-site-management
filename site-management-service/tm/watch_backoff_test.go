package tm_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	stompws "github.com/netcracker/qubership-core-lib-go-stomp-websocket/v3"
	"github.com/netcracker/qubership-core-lib-go/v3/configloader"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/tm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClient_StartWatching_ReconnectsQuicklyWhenTenantManagerComesUpLater(t *testing.T) {
	configloader.Init(configloader.EnvPropertySource())
	var calls atomic.Int32
	connected := make(chan struct{})
	connector := &wsConnectorMock{
		ConnectAndSubMock: func(context.Context, string, string) (*stompws.Subscription, error) {
			if calls.Add(1) <= 2 {
				return nil, errors.New("websocket: bad handshake")
			}
			close(connected)
			return &stompws.Subscription{FrameCh: make(chan *stompws.Frame)}, nil
		},
		DisconnectMock: func(context.Context) error { return nil },
	}
	// the retry timeout is the cap of the backoff, a fixed pause of this size would delay the connection by 20s
	client := tm.NewClient(nil, connector, 10*time.Second)

	start := time.Now()
	client.StartWatching(context.Background())

	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		require.Fail(t, "websocket was not connected after two failed attempts within 5s")
	}
	assert.Less(t, time.Since(start), 3*time.Second)
	assert.EqualValues(t, 3, calls.Load())
	client.StopWatching(context.Background())
}

func TestStopWatching_ReturnsWhileConnectIsBlocked(t *testing.T) {
	configloader.Init(configloader.EnvPropertySource())
	connector := &wsConnectorMock{
		ConnectAndSubMock: func(ctx context.Context, _, _ string) (*stompws.Subscription, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
		DisconnectMock: func(context.Context) error { return nil },
	}
	client := tm.NewClient(nil, connector, 10*time.Second)
	client.StartWatching(context.Background())

	start := time.Now()
	client.StopWatching(context.Background())

	assert.Less(t, time.Since(start), time.Second)
}
