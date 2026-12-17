package websocket

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	stompws "github.com/netcracker/qubership-core-lib-go-stomp-websocket/v3"
	"github.com/stretchr/testify/require"
)

func TestConnectAndSubscribe_ReturnsWhenContextCancelled(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	connector := newConnector(func(url.URL, websocket.Dialer, http.Header, stompws.ConnectionDialer) (*stompws.StompClient, error) {
		close(started)
		<-release
		return nil, errors.New("dial finished after cancel")
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := connector.ConnectAndSubscribe(ctx, "ws://tenant-manager/watch", "tenant")
		done <- err
	}()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("connect did not start")
	}
	cancel()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("connect did not return after cancel")
	}
	close(release)
}

func TestDisconnect_DoesNotHangOnDeadConnection(t *testing.T) {
	previous := disconnectTimeout
	disconnectTimeout = 100 * time.Millisecond
	t.Cleanup(func() { disconnectTimeout = previous })
	// a zero-value client has no processLoop, like a client whose socket already died
	connector := newConnector(nil)
	connector.stompClient = &stompws.StompClient{}

	done := make(chan error, 1)
	go func() { done <- connector.Disconnect(context.Background()) }()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Disconnect hung on a dead connection")
	}
}
