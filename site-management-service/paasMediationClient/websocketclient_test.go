package paasMediationClient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/netcracker/qubership-core-lib-go/v3/configloader"
	"github.com/netcracker/qubership-core-lib-go/v3/context-propagation/ctxmanager"
	"github.com/netcracker/qubership-core-lib-go/v3/security"
	"github.com/netcracker/qubership-core-lib-go/v3/security/rest"
	"github.com/netcracker/qubership-core-lib-go/v3/security/tokensource"
	"github.com/netcracker/qubership-core-lib-go/v3/serviceloader"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/paasMediationClient/domain"
	. "github.com/smarty/assertions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

type stubTokenProvider struct {
	security.DummyToken
}

func (p *stubTokenProvider) GetToken(context.Context) (string, error) {
	return "legacy-token", nil
}

type stubTokenSource struct {
	err error
}

func (s *stubTokenSource) GetAudienceToken(context.Context, tokensource.TokenAudience) (string, error) {
	return "k8s-token", s.err
}

func (s *stubTokenSource) GetServiceAccountToken(context.Context) (string, error) {
	return "", nil
}

var k8sTokenSource = &stubTokenSource{}

func init() {
	serviceloader.Register(100, &stubTokenProvider{})
	serviceloader.Register(100, k8sTokenSource)
}

type fakeWebsocketExecutor struct {
	handler http.Handler
	err     error
}

type badFakeWebsocketExecutor struct {
	attemptCounter int
	handler        http.Handler
	err            error
}

func (fakeWebsocketExecutor *fakeWebsocketExecutor) connect(ctx context.Context, targetAddress url.URL) (*websocket.Conn, *http.Response, error) {
	server := httptest.NewServer(fakeWebsocketExecutor.handler)
	defer server.Close()
	dialer := websocket.Dialer{}
	address := server.Listener.Addr().String
	logger.Info("Address %s", address())
	return dialer.Dial("ws://"+address(), nil)
}

func (executor *badFakeWebsocketExecutor) connect(ctx context.Context, targetAddress url.URL) (*websocket.Conn, *http.Response, error) {
	if executor.attemptCounter >= 10 {
		panic("Panic during websocket connect creation due to no more attempts")
	} else {
		executor.attemptCounter++
	}
	return nil, nil, errors.New("Fail websocket connect creation for test")
}

func TestCreateWebSocketClientForRoute(t *testing.T) {
	fakeExecutor := fakeWebsocketExecutor{}
	webSocketClient := WebSocketClient{
		websocketExecutor: &fakeExecutor,
		resource:          routesString,
		namespace:         "test-namespace",
		bus:               make(chan []byte, 50),
	}
	fakeExecutor.handler = http.HandlerFunc(createRouteHandler)
	go webSocketClient.initWebsocketClient(context.Background(), url.URL{Scheme: "ws", Host: "localhost:8080", Path: webSocketClient.generatePath()})
	timer := time.After(3 * time.Second)
	select {
	case <-timer:
		panic("Event on route creation was not gotten")
	case result := <-webSocketClient.bus:
		logger.Info("result %s", result)
		var routeUpdate = new(RouteUpdate)
		if err := json.Unmarshal(result, routeUpdate); err != nil {
			panic(err)
		}
		assertResult(So(routeUpdate.Type, ShouldEqual, updateTypeInit))

		result = <-webSocketClient.bus
		logger.Info("result %s", result)
		routeUpdate = new(RouteUpdate)
		if err := json.Unmarshal(result, routeUpdate); err != nil {
			panic(err)
		}

		assertResult(So(routeUpdate.Type, ShouldEqual, updateTypeAdded))
		assertResult(So(routeUpdate.RouteObject, ShouldResemble, domain.Route{Metadata: domain.Metadata{Name: "test-route", Namespace: "test-namespace"}}))
	}
}

func TestCreateWebSocketClientInitSignal(t *testing.T) {
	fakeExecutor := fakeWebsocketExecutor{}
	webSocketClient := WebSocketClient{
		websocketExecutor: &fakeExecutor,
		resource:          routesString,
		namespace:         "test-namespace",
		bus:               make(chan []byte, 50),
	}
	fakeExecutor.handler = http.HandlerFunc(closeOpenedConnection)
	go webSocketClient.initWebsocketClient(context.Background(), url.URL{Scheme: "ws", Host: "localhost:8080", Path: webSocketClient.generatePath()})
	timer := time.After(3 * time.Second)
	select {
	case <-timer:
		panic("Init signal has not been received")
	case result := <-webSocketClient.bus:
		logger.Info("result %s", result)
		var commonUpdate = new(CommonUpdate)
		if err := json.Unmarshal(result, commonUpdate); err != nil {
			panic(err)
		}
		assertResult(So(commonUpdate.Type, ShouldEqual, updateTypeInit))
		assertResult(So(commonUpdate.CommonObject, ShouldResemble, domain.CommonObject{Metadata: domain.Metadata{Namespace: "test-namespace"}}))
	}
}

func TestReconnectWebSocketClient(t *testing.T) {
	fakeExecutor := badFakeWebsocketExecutor{}
	webSocketClient := WebSocketClient{
		websocketExecutor: &fakeExecutor,
		resource:          routesString,
		namespace:         "test-namespace",
		bus:               make(chan []byte, 50),
	}
	fakeExecutor.handler = http.HandlerFunc(closeOpenedConnection)
	assert.Panics(t, func() {
		webSocketClient.initWebsocketClient(context.Background(), url.URL{Scheme: "ws", Host: "localhost:8080", Path: webSocketClient.generatePath()})
	})
}

func Test_httpRouteAdapter_SplitsIntoMultipleRouteUpdates(t *testing.T) {
	// Build HTTPRoute with two hostnames, one rule with one match and two backends
	r := gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "http-route",
			Namespace: "ns",
			Annotations: map[string]string{
				"x": "y",
			},
		},
		Spec: gatewayv1.HTTPRouteSpec{
			Hostnames: []gatewayv1.Hostname{"h1.example", "h2.example"},
			Rules: []gatewayv1.HTTPRouteRule{
				{
					Matches: []gatewayv1.HTTPRouteMatch{
						{Path: &gatewayv1.HTTPPathMatch{Value: strPtr("/p")}},
					},
					BackendRefs: []gatewayv1.HTTPBackendRef{
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "svc-a", Port: portPtr(8080)}}},
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "svc-b"}}}, // nil port -> defaults to 8080 in convertHTTPRoutes
					},
				},
			},
		},
	}

	// Wrap into websocket event payload
	objBytes, err := json.Marshal(r)
	assert.NoError(t, err)
	payload := []byte(fmt.Sprintf(`{"type":"ADDED","object":%s}`, string(objBytes)))

	messages, err := httpRouteAdapter(payload)
	assert.NoError(t, err)
	// 2 hosts x 2 backends x 1 match = 4 updates
	assert.Equal(t, 4, len(messages))

	// Collect and assert each update
	for _, msg := range messages {
		var upd RouteUpdate
		assert.NoError(t, json.Unmarshal(msg, &upd))
		assert.Equal(t, updateTypeAdded, upd.Type)
		assert.Equal(t, "ns", upd.RouteObject.Metadata.Namespace)
		assert.Equal(t, "http-route", upd.RouteObject.Metadata.Name)
		assert.Contains(t, []string{"h1.example", "h2.example"}, upd.RouteObject.Spec.Host)
		assert.Equal(t, "/p", upd.RouteObject.Spec.Path)
		assert.Contains(t, []string{"svc-a", "svc-b"}, upd.RouteObject.Spec.Service.Name)
		if upd.RouteObject.Spec.Service.Name == "svc-a" {
			assert.Equal(t, int32(8080), upd.RouteObject.Spec.Port.TargetPort)
		} else {
			// svc-b defaults to 8080 per convertHTTPRoutes fallback
			assert.Equal(t, int32(8080), upd.RouteObject.Spec.Port.TargetPort)
		}
	}
}

func Test_grpcRouteAdapter_SplitsIntoRouteUpdates(t *testing.T) {
	r := gatewayv1.GRPCRoute{
		ObjectMeta: metav1.ObjectMeta{Name: "grpc-route", Namespace: "ns"},
		Spec: gatewayv1.GRPCRouteSpec{
			Hostnames: []gatewayv1.Hostname{"api.example"},
			Rules: []gatewayv1.GRPCRouteRule{
				{
					BackendRefs: []gatewayv1.GRPCBackendRef{
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "svc-x", Port: portPtr(9090)}}},
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "svc-y"}}},
					},
				},
			},
		},
	}

	objBytes, err := json.Marshal(r)
	assert.NoError(t, err)
	payload := []byte(fmt.Sprintf(`{"type":"MODIFIED","object":%s}`, string(objBytes)))

	messages, err := grpcRouteAdapter(payload)
	assert.NoError(t, err)
	assert.Equal(t, 2, len(messages))

	for _, msg := range messages {
		var upd RouteUpdate
		assert.NoError(t, json.Unmarshal(msg, &upd))
		assert.Equal(t, updateTypeModified, upd.Type)
		assert.Equal(t, "grpc-route", upd.RouteObject.Metadata.Name)
		assert.Equal(t, "ns", upd.RouteObject.Metadata.Namespace)
		assert.Equal(t, "api.example", upd.RouteObject.Spec.Host)
		assert.Equal(t, "/", upd.RouteObject.Spec.Path)
		if upd.RouteObject.Spec.Service.Name == "svc-x" {
			assert.Equal(t, int32(9090), upd.RouteObject.Spec.Port.TargetPort)
		} else {
			assert.Equal(t, int32(0), upd.RouteObject.Spec.Port.TargetPort)
		}
	}
}

func TestCreateWebSocketClientWithAdapter_DuplicatesMessages(t *testing.T) {
	fakeExecutor := fakeWebsocketExecutor{}
	webSocketClient := WebSocketClient{
		websocketExecutor: &fakeExecutor,
		resource:          httpRoutesString,
		namespace:         "test-namespace",
		bus:               make(chan []byte, 50),
		adapter: func(b []byte) ([][]byte, error) {
			// Duplicate message to simulate adapter splitting logic
			return [][]byte{b, b}, nil
		},
	}
	fakeExecutor.handler = http.HandlerFunc(createRouteHandler)
	go webSocketClient.initWebsocketClient(context.Background(), url.URL{Scheme: "ws", Host: "localhost:8080", Path: webSocketClient.generatePath()})

	// First message must be init signal
	select {
	case <-time.After(3 * time.Second):
		t.Fatal("init signal not received")
	case result := <-webSocketClient.bus:
		var commonUpdate = new(CommonUpdate)
		if err := json.Unmarshal(result, commonUpdate); err != nil {
			t.Fatal(err)
		}
		assert.Equal(t, updateTypeInit, commonUpdate.Type)
		assert.Equal(t, domain.CommonObject{Metadata: domain.Metadata{Namespace: "test-namespace"}}, commonUpdate.CommonObject)
	}

	// Next two messages should be duplicated by adapter
	for i := 0; i < 2; i++ {
		select {
		case <-time.After(3 * time.Second):
			t.Fatalf("expected adapted message %d not received", i+1)
		case result := <-webSocketClient.bus:
			var routeUpdate = new(RouteUpdate)
			if err := json.Unmarshal(result, routeUpdate); err != nil {
				t.Fatal(err)
			}
			assert.Equal(t, updateTypeAdded, routeUpdate.Type)
			assert.Equal(t, domain.Route{Metadata: domain.Metadata{Name: "test-route", Namespace: "test-namespace"}}, routeUpdate.RouteObject)
		}
	}
}

func createRouteHandler(w http.ResponseWriter, r *http.Request) {
	logger.Info("Get request on websocket connect")
	upgrader := websocket.Upgrader{}
	c, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer c.Close()
	routeUpdate := RouteUpdate{
		Type:        updateTypeAdded,
		RouteObject: domain.Route{Metadata: domain.Metadata{Name: "test-route", Namespace: "test-namespace"}},
	}
	reqBodyBytes := new(bytes.Buffer)
	if err := json.NewEncoder(reqBodyBytes).Encode(routeUpdate); err != nil {
		panic(err)
	}
	reqBodyBytes.Bytes()
	err = c.WriteMessage(websocket.TextMessage, reqBodyBytes.Bytes())
}

func closeOpenedConnection(w http.ResponseWriter, r *http.Request) {
	logger.Info("Get request on websocket connect")
	upgrader := websocket.Upgrader{}
	c, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	c.Close()
}

// paasMediationServer accepts a websocket from a request whose Authorization is acceptedAuth, answers 401 to any other,
// and records the headers of each request.
func paasMediationServer(t *testing.T, acceptedAuth string) (url.URL, *[]http.Header) {
	var gotHeaders []http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = append(gotHeaders, r.Header.Clone())
		if r.Header.Get("Authorization") != acceptedAuth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		conn, err := (&websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}).Upgrade(w, r, nil)
		if err == nil {
			conn.Close()
		}
	}))
	t.Cleanup(server.Close)
	serverURL, err := url.Parse(server.URL)
	assert.NoError(t, err)
	return url.URL{Scheme: "ws", Host: serverURL.Host, Path: "/watchapi/v2/namespaces/test-namespace/routes"}, &gotHeaders
}

func newExecutor(t *testing.T, mode security.M2MAuthMode) *defaultWebsocketExecutor {
	t.Setenv(security.M2MAuthModeEnv, string(mode))
	return &defaultWebsocketExecutor{m2mRequestSender: rest.NewM2MRequestSender()}
}

type wsHandshakeContextKey struct{}

type wsHandshakeContextObject struct{}

func (wsHandshakeContextObject) Serialize() (map[string]string, error) {
	return map[string]string{
		"Authorization": "Bearer from-context",
		"X-Request-Id":  "ctx-req",
	}, nil
}

type wsHandshakeContextProvider struct{}

func (wsHandshakeContextProvider) Provide(ctx context.Context, _ map[string]interface{}) context.Context {
	return ctx
}

func (wsHandshakeContextProvider) InitLevel() int { return 0 }

func (wsHandshakeContextProvider) ContextName() string { return "ws-handshake-test" }

func (wsHandshakeContextProvider) Set(ctx context.Context, object interface{}) (context.Context, error) {
	return context.WithValue(ctx, wsHandshakeContextKey{}, object), nil
}

func (wsHandshakeContextProvider) Get(ctx context.Context) interface{} {
	return ctx.Value(wsHandshakeContextKey{})
}

func TestDefaultWebsocketExecutor_PropagatesContextHeadersAndKeepsAuthorization(t *testing.T) {
	ctxmanager.RegisterSingle(wsHandshakeContextProvider{})
	ctx, err := ctxmanager.SetContextObject(context.Background(), "ws-handshake-test", wsHandshakeContextObject{})
	require.NoError(t, err)
	target, gotHeaders := paasMediationServer(t, "Bearer legacy-token")

	conn, _, err := newExecutor(t, security.M2MAuthModeLegacy).connect(ctx, target)

	require.NoError(t, err)
	conn.Close()
	require.Len(t, *gotHeaders, 1)
	assert.Equal(t, "Bearer legacy-token", (*gotHeaders)[0].Get("Authorization"))
	assert.Equal(t, "ctx-req", (*gotHeaders)[0].Get("X-Request-Id"))
}

func TestDefaultWebsocketExecutor_DialsWithM2MToken(t *testing.T) {
	target, gotHeaders := paasMediationServer(t, "Bearer legacy-token")

	conn, _, err := newExecutor(t, security.M2MAuthModeLegacy).connect(context.Background(), target)

	require.NoError(t, err)
	conn.Close()
	assert.Len(t, *gotHeaders, 1)
	assert.Equal(t, "Bearer legacy-token", (*gotHeaders)[0].Get("Authorization"))
	assert.Equal(t, "https://"+target.Host, (*gotHeaders)[0].Get("Origin"))
}

func TestDefaultWebsocketExecutor_HybridRedialsWithLegacyTokenAfter401(t *testing.T) {
	target, gotHeaders := paasMediationServer(t, "Bearer legacy-token")

	conn, resp, err := newExecutor(t, security.M2MAuthModeHybrid).connect(context.Background(), target)

	require.NoError(t, err)
	conn.Close()
	assert.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	var gotAuth []string
	for _, h := range *gotHeaders {
		gotAuth = append(gotAuth, h.Get("Authorization"))
	}
	assert.Equal(t, []string{"Bearer k8s-token", "Bearer legacy-token"}, gotAuth)
}

func TestDefaultWebsocketExecutor_K8sReturns401WithoutRedialing(t *testing.T) {
	target, gotHeaders := paasMediationServer(t, "Bearer legacy-token")

	_, resp, err := newExecutor(t, security.M2MAuthModeK8s).connect(context.Background(), target)

	require.Error(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Len(t, *gotHeaders, 1)
}

func TestWebsocketScheme(t *testing.T) {
	for base, want := range map[string]string{
		"http://paas-mediation:8080":  "ws",
		"ws://paas-mediation:8080":    "ws",
		"https://paas-mediation:8443": "wss",
		"wss://paas-mediation:8443":   "wss",
		"//paas-mediation:8080":       "ws",
	} {
		u, err := url.Parse(base)
		require.NoError(t, err)
		assert.Equal(t, want, websocketScheme(u), base)
	}
}

func TestGeneratePath(t *testing.T) {
	c := &WebSocketClient{namespace: "ns", resource: "routes"}
	assert.Equal(t, "/watchapi/v2/namespaces/ns/routes", c.generatePath())
}

// watchServer upgrades every request to a websocket, records the requested path and sends the given messages.
func watchServer(t *testing.T, messages ...string) (*url.URL, *string) {
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		conn, err := (&websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for _, m := range messages {
			_ = conn.WriteMessage(websocket.TextMessage, []byte(m))
		}
		_, _, _ = conn.ReadMessage()
	}))
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL)
	require.NoError(t, err)
	return base, &gotPath
}

func receive(t *testing.T, ch chan []byte) string {
	select {
	case m := <-ch:
		return string(m)
	case <-time.After(5 * time.Second):
		t.Fatal("no message received from websocket client")
		return ""
	}
}

func TestCreateWebSocketClient_ConnectsToPaasMediationDirectly(t *testing.T) {
	t.Setenv(security.M2MAuthModeEnv, string(security.M2MAuthModeLegacy))
	configloader.Init(configloader.EnvPropertySource())
	base, gotPath := watchServer(t, "payload")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan []byte, 10)

	CreateWebSocketClient(ctx, &ch, base, "test-namespace", "routes")

	assert.Contains(t, receive(t, ch), `"type":"INIT"`)
	assert.Equal(t, "payload", receive(t, ch))
	assert.Equal(t, "/watchapi/v2/namespaces/test-namespace/routes", *gotPath)
}

func TestCreateWebSocketClientWithAdapter_AdaptsMessages(t *testing.T) {
	t.Setenv(security.M2MAuthModeEnv, string(security.M2MAuthModeLegacy))
	configloader.Init(configloader.EnvPropertySource())
	base, _ := watchServer(t, "raw")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan []byte, 10)

	CreateWebSocketClientWithAdapter(ctx, &ch, base, "test-namespace", "routes", func(m []byte) ([][]byte, error) {
		return [][]byte{append([]byte("adapted-"), m...)}, nil
	})

	receive(t, ch) // init signal
	assert.Equal(t, "adapted-raw", receive(t, ch))
}
