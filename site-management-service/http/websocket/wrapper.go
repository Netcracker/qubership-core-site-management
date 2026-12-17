package websocket

import (
	"context"
	"time"

	"github.com/go-errors/errors"
	"github.com/gorilla/websocket"
	stompws "github.com/netcracker/qubership-core-lib-go-stomp-websocket/v3"
	"github.com/netcracker/qubership-core-lib-go/v3/logging"
	"net/http"
	"net/url"
)

// handshakeTimeout bounds a dial that StopWatching has already abandoned.
const handshakeTimeout = 30 * time.Second

// disconnectTimeout bounds waiting for the STOMP receipt on close.
var disconnectTimeout = 5 * time.Second

var logger logging.Logger

func init() {
	logger = logging.GetLogger("websocket")
}

type ConnectFunc func(url.URL, websocket.Dialer, http.Header, stompws.ConnectionDialer) (*stompws.StompClient, error)

type Connector struct {
	dialer           websocket.Dialer
	header           http.Header
	connectionDialer stompws.ConnectionDialer
	stompClient      *stompws.StompClient
	connect          ConnectFunc
}

func newConnector(connectFunc ConnectFunc) *Connector {
	connector := &Connector{
		dialer:           websocket.Dialer{HandshakeTimeout: handshakeTimeout},
		header:           http.Header{},
		connectionDialer: &ConnectionDial{},
		connect:          connectFunc,
	}
	return connector
}

func NewConnector() *Connector {
	return newConnector(stompws.Connect)
}

func (c *Connector) ConnectAndSubscribe(ctx context.Context, destination string, topic string) (*stompws.Subscription, error) {
	wsURL, err := url.Parse(destination)
	if err != nil {
		return nil, errors.New(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	header := c.header.Clone()
	delete(header, "Authorization")

	type result struct {
		client *stompws.StompClient
		sub    *stompws.Subscription
		err    error
	}
	done := make(chan result, 1)
	go func() {
		stompClient, err := c.connect(*wsURL, c.dialer, header, c.connectionDialer)
		if err != nil {
			done <- result{err: err}
			return
		}
		subscription, err := stompClient.Subscribe(topic)
		if err != nil {
			_ = stompClient.Disconnect()
			done <- result{err: err}
			return
		}
		done <- result{client: stompClient, sub: subscription}
	}()

	select {
	case <-ctx.Done():
		go func() {
			res := <-done
			if res.client != nil {
				_ = res.client.Disconnect()
			}
		}()
		return nil, ctx.Err()
	case res := <-done:
		if res.err != nil {
			logger.ErrorC(ctx, "Can't connect to websocket: %s", res.err)
			return nil, errors.New(res.err)
		}
		c.stompClient = res.client
		logger.InfoC(ctx, "Subscribed to '%s' topic", topic)
		return res.sub, nil
	}
}

func (c *Connector) Disconnect(ctx context.Context) error {
	client := c.stompClient
	c.stompClient = nil
	if client == nil {
		return nil
	}
	logger.InfoC(ctx, "Closing websocket connection")
	// StompClient.Disconnect waits for a STOMP receipt and blocks forever when the socket is already dead
	// (processLoop has exited), so it must not be able to hang the watcher or StopWatching.
	done := make(chan error, 1)
	go func() { done <- client.Disconnect() }()
	select {
	case err := <-done:
		return err
	case <-time.After(disconnectTimeout):
		logger.WarnC(ctx, "Timed out closing websocket connection")
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
