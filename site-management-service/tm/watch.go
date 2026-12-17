package tm

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/go-errors/errors"
	stompws "github.com/netcracker/qubership-core-lib-go-stomp-websocket/v3"
	"runtime/debug"
	"time"
)

type TenantWatchEventType string

var webSocketPath = "ws://internal-gateway-service:8080/api/v4/tenant-manager/watch"

const (
	tenantTopic = "/channels/tenants"
)

const (
	EventTypeSubscribed TenantWatchEventType = "SUBSCRIBED"
	EventTypeCreated    TenantWatchEventType = "CREATED"
	EventTypeModified   TenantWatchEventType = "MODIFIED"
	EventTypeDeleted    TenantWatchEventType = "DELETED"
)

var eventTypes = []TenantWatchEventType{
	EventTypeSubscribed,
	EventTypeCreated,
	EventTypeModified,
	EventTypeDeleted,
}

type TenantWatchEvent struct {
	Type    TenantWatchEventType `json:"type"`
	Tenants []Tenant             `json:"tenants,omitempty"`
}

func (e *TenantWatchEvent) String() string {
	return fmt.Sprintf("TenantWatchEvent{type=%s,tenants=%s}", e.Type, e.Tenants)
}

type WebSocketConnector interface {
	ConnectAndSubscribe(ctx context.Context, webSocketURL string, topic string) (*stompws.Subscription, error)
	Disconnect(ctx context.Context) error
}

func (c *Client) SubscribeToEvent(event TenantWatchEventType, callback func(context.Context, TenantWatchEvent) error) {
	c.Lock()
	defer c.Unlock()
	c.callbacksMap[event] = append(c.callbacksMap[event], callback)
}

func (c *Client) SubscribeToAll(callback func(ctx context.Context, event TenantWatchEvent) error) {
	c.Lock()
	defer c.Unlock()
	for _, eventType := range eventTypes {
		c.callbacksMap[eventType] = append(c.callbacksMap[eventType], callback)
	}
}

func (c *Client) SubscribeToAllExcept(subEventType TenantWatchEventType, callback func(context.Context, TenantWatchEvent) error) {
	c.Lock()
	defer c.Unlock()
	for _, eventType := range eventTypes {
		if eventType != subEventType {
			c.callbacksMap[eventType] = append(c.callbacksMap[eventType], callback)
		}
	}
}

func (c *Client) isWatching() bool {
	c.RLock()
	defer c.RUnlock()
	return c.watchingActive
}

func (c *Client) setConnected(connected bool) {
	c.Lock()
	c.wsConnected = connected
	c.Unlock()
}

// waitOrStop pauses for delay, or returns false when watching was stopped.
func (c *Client) waitOrStop(delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-c.quit:
		return false
	case <-timer.C:
		return c.isWatching()
	}
}

// StartWatching method runs goroutine with two cycles. First cycle connects to tenant-manager web socket.
// If connection failed it would try one more time after one second. Reading frames from tenant-manager also.
// To stop goroutine use method StopWatching
// ctx context.Context argument uses only for logging
func (c *Client) StartWatching(ctx context.Context) {
	watchCtx, cancel := context.WithCancel(ctx)
	c.Lock()
	c.watchingActive = true
	c.stopWatch = cancel
	c.Unlock()
	select {
	case <-c.quit:
	default:
	}
	logger.InfoC(ctx, "Watching tenant-manager has been started.")
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		connectDelay := initialConnectDelay(c.wsRetryTimeout)
		for c.isWatching() {
			subscription, err := c.wsConnector.ConnectAndSubscribe(watchCtx, webSocketPath, tenantTopic)
			if err != nil {
				logger.ErrorC(ctx, "Failed to prepare websocket connection %s", err)
				if !c.waitOrStop(connectDelay) {
					return
				}
				connectDelay = nextConnectDelay(connectDelay, c.wsRetryTimeout)
				continue
			}
			connectDelay = initialConnectDelay(c.wsRetryTimeout)
			c.setConnected(true)
			func() {
				defer func() {
					if err := c.wsConnector.Disconnect(ctx); err != nil {
						logger.ErrorC(ctx, "Failed to disconnect websocket: %s", err)
					}
					c.setConnected(false)
				}()
				for {
					select {
					case frame, ok := <-subscription.FrameCh:
						if !ok {
							logger.WarnC(ctx, "Can't read from websocket. Connection was closed by server")
							c.waitOrStop(c.wsRetryTimeout)
							return
						}
						logger.DebugC(ctx, "Received frame from tenant-manager %s", frame)
						var tenantEvent = new(TenantWatchEvent)
						if len(frame.Body) == 0 {
							logger.WarnC(ctx, "Received frame from tenant-manager has empty Body.")
							continue
						}
						if err := json.Unmarshal([]byte(frame.Body), tenantEvent); err != nil {
							logger.ErrorC(ctx, "Failed to unmarshal frame body. Frame body: '%s'. Error: %s", frame.Body, err)
							continue
						}
						logger.InfoC(ctx, "Received tenantWatchEvent of type '%s'", tenantEvent.Type)
						if tenantEvent.Tenants == nil {
							logger.WarnC(ctx, "Received frame has no tenants. Event: '%s'", tenantEvent)
							continue
						}
						c.RLock()
						if callbacks, ok := c.callbacksMap[tenantEvent.Type]; ok {
							for _, callback := range callbacks {
								func() {
									defer func() {
										if r := recover(); r != nil {
											logger.ErrorC(ctx, "Callback threw panic: \n%s", debug.Stack())
										}
									}()
									if err := callback(ctx, *tenantEvent); err != nil {
										logger.ErrorC(ctx, "One of callbacks failed with error: %s.", err)
										if stackErr, ok := err.(*errors.Error); ok {
											logger.ErrorC(ctx, "Stack: %s", stackErr.ErrorStack())
										}
									}
								}()
							}
						} else {
							logger.WarnC(ctx, "There are no registered callbacks for event type %s", tenantEvent.Type)
						}
						c.RUnlock()
					case <-c.quit:
						return
					}
				}
			}()
		}
		logger.InfoC(ctx, "Watching tenant-manager has been stopped.")
	}()
}

// wsConnectInitialDelay is the first pause after a failed connection to tenant-manager. The pause doubles on every
// further failure up to wsRetryTimeout, so tenant-manager is picked up within a second when it comes up shortly after
// site-management instead of waiting out the full retry timeout.
const wsConnectInitialDelay = 500 * time.Millisecond

func initialConnectDelay(maxDelay time.Duration) time.Duration {
	return min(wsConnectInitialDelay, maxDelay)
}

func nextConnectDelay(current, maxDelay time.Duration) time.Duration {
	return min(current*2, maxDelay)
}

// StopWatching stops watching gracefully
func (c *Client) StopWatching(ctx context.Context) {
	c.Lock()
	c.watchingActive = false
	cancel := c.stopWatch
	c.stopWatch = nil
	c.Unlock()
	if cancel != nil {
		cancel()
	}
	logger.InfoC(ctx, "Watching tenant-manager is shutting down...")
	select {
	case c.quit <- 0:
	default:
	}
	c.wg.Wait()
}
