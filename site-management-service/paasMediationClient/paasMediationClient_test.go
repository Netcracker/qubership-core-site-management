package paasMediationClient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/netcracker/qubership-core-lib-go/v3/configloader"
	"github.com/netcracker/qubership-core-lib-go/v3/security"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/paasMediationClient/domain"
	. "github.com/smarty/assertions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

type (
	fakeHttpExecutor struct {
		response                          *fasthttp.Response
		isCreateSecureRequestMethodCalled bool
		requestUrl                        string
	}

	multiResponseHttpExecutor struct {
		mu                                sync.Mutex
		responses                         map[string]*fasthttp.Response
		isCreateSecureRequestMethodCalled bool
		requestUrls                       []string
	}
)

func (fakeHttpExecutor *fakeHttpExecutor) doRequest(_ context.Context, url string, _ string, _ []byte) (*fasthttp.Response, error) {
	fakeHttpExecutor.isCreateSecureRequestMethodCalled = true
	fakeHttpExecutor.requestUrl = url
	return fakeHttpExecutor.response, nil
}

func (m *multiResponseHttpExecutor) doRequest(_ context.Context, url, _ string, _ []byte) (*fasthttp.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.isCreateSecureRequestMethodCalled = true
	m.requestUrls = append(m.requestUrls, url)
	if response, ok := m.responses[url]; ok {
		return response, nil
	}
	// Return a default 200 response if URL not found in map
	response := fasthttp.AcquireResponse()
	response.SetStatusCode(200)
	response.SetBody([]byte("[]"))
	return response, nil
}

func newMultiResponseHttpExecutor() *multiResponseHttpExecutor {
	return &multiResponseHttpExecutor{
		responses:                         make(map[string]*fasthttp.Response),
		isCreateSecureRequestMethodCalled: false,
		requestUrls:                       make([]string, 0),
	}
}

func (m *multiResponseHttpExecutor) addResponse(url string, responseBody interface{}, httpCode int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	response := fasthttp.AcquireResponse()
	responseByte, _ := json.Marshal(responseBody)
	response.SetBody(responseByte)
	response.SetStatusCode(httpCode)
	m.responses[url] = response
}

func newFakeHttpExecutor(responseBody interface{}, httpCode int) *fakeHttpExecutor {
	httpExecutor := fakeHttpExecutor{}
	response := fasthttp.AcquireResponse()
	responseByte, _ := json.Marshal(responseBody)
	response.SetBody(responseByte)
	response.SetStatusCode(httpCode)
	httpExecutor.response = response
	httpExecutor.isCreateSecureRequestMethodCalled = false
	return &httpExecutor
}

func TestUpdateRoutesCacheByCreateEvent(t *testing.T) {
	compositeCacheTest := &CompositeCache{
		routesCache: &RoutesCache{
			mutex: &sync.RWMutex{},
			routes: map[string]*map[string]domain.Route{
				"test-namespace": {},
			},
		}}
	routeUpdateEvent := RouteUpdate{
		Type:        updateTypeAdded,
		RouteObject: domain.Route{Metadata: domain.Metadata{Namespace: "test-namespace"}},
	}
	compositeCacheTest.updateRoutesCache(context.Background(), &routeUpdateEvent)
	assertResult(So(compositeCacheTest.routesCache.routes, ShouldHaveLength, 1))
}

func TestUpdateRoutesCacheByDeleteEvent(t *testing.T) {
	compositeCacheTest := &CompositeCache{
		routesCache: &RoutesCache{
			mutex: &sync.RWMutex{},
			routes: map[string]*map[string]domain.Route{
				"test-namespace": {
					domain.Route{Metadata: domain.Metadata{Name: "route-one"}}.CacheKey(): {},
					domain.Route{Metadata: domain.Metadata{Name: "route-two"}}.CacheKey(): {},
				},
			},
		}}
	routeEvent := RouteUpdate{
		Type:        updateTypeDeleted,
		RouteObject: domain.Route{Metadata: domain.Metadata{Namespace: "test-namespace", Name: "route-one"}},
	}
	compositeCacheTest.updateRoutesCache(context.Background(), &routeEvent)
	assertResult(So(compositeCacheTest.routesCache.routes, ShouldHaveLength, 1))
}

func TestUpdateRoutesCacheByInitEvent(t *testing.T) {

	oneRoute := domain.Route{Metadata: domain.Metadata{Name: "route-one"}}
	twoRoute := domain.Route{Metadata: domain.Metadata{Name: "route-two"}}
	routes := []domain.Route{
		oneRoute,
		twoRoute,
	}

	fakeExec := newFakeHttpExecutor(&routes, 200)

	paasClient := &PaasMediationClient{PaasMediationAddress: testPaasMediationAddress(), httpExecutor: fakeExec}
	compositeCacheTest := &CompositeCache{
		routesCache: &RoutesCache{
			mutex: &sync.RWMutex{},
			routes: map[string]*map[string]domain.Route{
				"test-namespace": {
					"route-one":   {},
					"route-two":   {},
					"route-three": {},
				},
			},
			initCache: paasClient.initRoutesMapInCache,
		}}
	paasClient.cache = compositeCacheTest
	routeEvent := RouteUpdate{
		Type:        updateTypeInit,
		RouteObject: domain.Route{Metadata: domain.Metadata{Namespace: "test-namespace"}},
	}
	paasClient.cache.updateRoutesCache(context.Background(), &routeEvent)

	routesRes := *compositeCacheTest.routesCache.routes["test-namespace"]
	assertResult(So(fakeExec.isCreateSecureRequestMethodCalled, ShouldBeTrue))
	assertResult(So(routesRes, ShouldHaveLength, 2))
	for _, route := range []domain.Route{oneRoute, twoRoute} {
		_, ok := routesRes[route.CacheKey()]
		assert.True(t, ok)
	}
}

func TestUpdateRoutesCache_HTTPRouteAndGRPCRouteSameName(t *testing.T) {
	namespace := "cloud-core"
	routeName := "cloud-administrator"

	httpRoute := domain.Route{
		Metadata: domain.Metadata{
			Kind:      domain.RouteKindHTTP,
			Name:      routeName,
			Namespace: namespace,
		},
		Spec: domain.RouteSpec{
			Host:    "test-hhtproute.example.com",
			Service: domain.Target{Name: "cloud-administrator-fe"},
		},
	}
	grpcRoute := domain.Route{
		Metadata: domain.Metadata{
			Kind:      domain.RouteKindGRPC,
			Name:      routeName,
			Namespace: namespace,
		},
		Spec: domain.RouteSpec{
			Host:    "test-grpcroute.example.com",
			Service: domain.Target{Name: "tenant-self-service-backend-v1"},
		},
	}

	compositeCacheTest := newRoutesCompositeCache(namespace)

	for _, updateType := range []string{updateTypeAdded, updateTypeCreated, updateTypeModified} {
		t.Run(updateType, func(t *testing.T) {
			cache := newRoutesCompositeCache(namespace)
			cache.updateRoutesCache(context.Background(), &RouteUpdate{Type: updateType, RouteObject: httpRoute})
			cache.updateRoutesCache(context.Background(), &RouteUpdate{Type: updateType, RouteObject: grpcRoute})

			routesRes := *cache.routesCache.routes[namespace]
			assert.Len(t, routesRes, 2)
			assert.Equal(t, "test-hhtproute.example.com", routesRes[httpRoute.CacheKey()].Spec.Host)
			assert.Equal(t, "test-grpcroute.example.com", routesRes[grpcRoute.CacheKey()].Spec.Host)
		})
	}

	compositeCacheTest.updateRoutesCache(context.Background(), &RouteUpdate{Type: updateTypeAdded, RouteObject: httpRoute})
	compositeCacheTest.updateRoutesCache(context.Background(), &RouteUpdate{Type: updateTypeAdded, RouteObject: grpcRoute})
	compositeCacheTest.updateRoutesCache(context.Background(), &RouteUpdate{Type: updateTypeDeleted, RouteObject: grpcRoute})

	routesRes := *compositeCacheTest.routesCache.routes[namespace]
	assert.Len(t, routesRes, 1)
	_, grpcStillPresent := routesRes[grpcRoute.CacheKey()]
	_, httpStillPresent := routesRes[httpRoute.CacheKey()]
	assert.False(t, grpcStillPresent)
	assert.True(t, httpStillPresent)
}

func newRoutesCompositeCache(namespace string) *CompositeCache {
	return &CompositeCache{
		routesCache: &RoutesCache{
			mutex: &sync.RWMutex{},
			routes: map[string]*map[string]domain.Route{
				namespace: {},
			},
		},
	}
}

func TestInitRoutesMapInCache_HTTPRouteAndGRPCRouteSameName(t *testing.T) {
	namespace := "cloud-core"
	routeName := "cloud-administrator"
	paasMediation, err := url.Parse("http://paas-mediation:8080")
	assert.NoError(t, err)

	mockExecutor := newMultiResponseHttpExecutor()
	mockExecutor.addResponse(
		"http://paas-mediation:8080/api/v2/namespaces/"+namespace+"/routes",
		[]domain.Route{},
		200,
	)
	mockExecutor.addResponse(
		"http://paas-mediation:8080/api/v2/namespaces/"+namespace+"/gateway/httproutes",
		[]gatewayv1.HTTPRoute{{
			ObjectMeta: metav1.ObjectMeta{Name: routeName, Namespace: namespace},
			Spec: gatewayv1.HTTPRouteSpec{
				Hostnames: []gatewayv1.Hostname{"test-hhtproute.example.com"},
				Rules: []gatewayv1.HTTPRouteRule{{
					Matches:     []gatewayv1.HTTPRouteMatch{{Path: &gatewayv1.HTTPPathMatch{Value: strPtr("/")}}},
					BackendRefs: []gatewayv1.HTTPBackendRef{{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "cloud-administrator-fe", Port: portPtr(8080)}}}},
				}},
			},
		}},
		200,
	)
	mockExecutor.addResponse(
		"http://paas-mediation:8080/api/v2/namespaces/"+namespace+"/gateway/grpcroutes",
		[]gatewayv1.GRPCRoute{{
			ObjectMeta: metav1.ObjectMeta{Name: routeName, Namespace: namespace},
			Spec: gatewayv1.GRPCRouteSpec{
				Hostnames: []gatewayv1.Hostname{"test-grpcroute.example.com"},
				Rules: []gatewayv1.GRPCRouteRule{{
					BackendRefs: []gatewayv1.GRPCBackendRef{{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "tenant-self-service-backend-v1", Port: portPtr(8080)}}}},
				}},
			},
		}},
		200,
	)

	paasClient := &PaasMediationClient{
		httpExecutor:                   mockExecutor,
		PaasMediationAddress:           paasMediation,
		enableGatewayApiRoutesWatching: true,
		cache: &CompositeCache{
			routesCache: &RoutesCache{
				mutex:  &sync.RWMutex{},
				routes: map[string]*map[string]domain.Route{},
			},
		},
	}

	paasClient.initRoutesMapInCache(context.Background(), namespace)

	cachedRoutes := *paasClient.cache.routesCache.routes[namespace]
	assert.Len(t, cachedRoutes, 2)
	assert.Equal(t, "test-hhtproute.example.com", cachedRoutes["HTTPRoute/"+routeName].Spec.Host)
	assert.Equal(t, "test-grpcroute.example.com", cachedRoutes["GRPCRoute/"+routeName].Spec.Host)
}

func TestGetRoutesWithoutCache_CacheKey(t *testing.T) {
	testData := prepareRoutesTestData()
	mockExecutor := newMultiResponseHttpExecutor()
	mockExecutor.addResponse(testData.regularRoutesUrl, testData.regularRoutes, 200)

	paasClient := &PaasMediationClient{
		httpExecutor:                   mockExecutor,
		PaasMediationAddress:           testData.paasMediation,
		enableGatewayApiRoutesWatching: false,
	}

	routes, err := paasClient.getRoutesWithoutCache(context.Background(), testData.namespace)
	assert.NoError(t, err)
	assert.Len(t, routes, 1)
	assert.Equal(t, "Route/regular-route", routes[0].CacheKey())
}

func TestUpdateRoutesCacheByInitEventNewNamespace(t *testing.T) {

	oneRoute := domain.Route{Metadata: domain.Metadata{Name: "route-three"}}
	twoRoute := domain.Route{Metadata: domain.Metadata{Name: "route-four"}}
	routes := []domain.Route{
		oneRoute,
		twoRoute,
	}

	fakeExec := newFakeHttpExecutor(&routes, 200)

	paasClient := &PaasMediationClient{PaasMediationAddress: testPaasMediationAddress(), httpExecutor: fakeExec}
	compositeCacheTest := &CompositeCache{
		routesCache: &RoutesCache{
			mutex: &sync.RWMutex{},
			routes: map[string]*map[string]domain.Route{
				"test-namespace": {
					"route-one":   {},
					"route-two":   {},
					"route-three": {},
				},
			},
			initCache: paasClient.initRoutesMapInCache,
		}}
	paasClient.cache = compositeCacheTest
	routeEvent := RouteUpdate{
		Type:        updateTypeInit,
		RouteObject: domain.Route{Metadata: domain.Metadata{Namespace: "new-test-namespace"}},
	}
	paasClient.cache.updateRoutesCache(context.Background(), &routeEvent)

	routesRes := *compositeCacheTest.routesCache.routes["new-test-namespace"]
	assertResult(So(fakeExec.isCreateSecureRequestMethodCalled, ShouldBeTrue))
	assertResult(So(routesRes, ShouldHaveLength, 2))
	for _, route := range []domain.Route{oneRoute, twoRoute} {
		_, ok := routesRes[route.CacheKey()]
		assert.True(t, ok)
	}
}

func TestCreateRoute(t *testing.T) {
	route := domain.Route{Metadata: domain.Metadata{Name: "route-one", Namespace: "test-namespace"}}
	httpExecutor := newFakeHttpExecutor(&route, 201)
	paasMediation, e := url.Parse("http://paas-mediation:8080")
	if e != nil {
		panic(e)
	}
	paasClient := createPaasClientWithRouteCache(httpExecutor, paasMediation)
	err := paasClient.CreateRoute(context.Background(), &route, "test-namespace")
	if err != nil {
		panic(err)
	}
	assertResult(So(httpExecutor.isCreateSecureRequestMethodCalled, ShouldBeTrue))
	assertResult(So(httpExecutor.requestUrl, ShouldEqual, "http://paas-mediation:8080/api/v2/namespaces/test-namespace/routes"))
	assert.Equal(t, 1, len(*paasClient.cache.routesCache.routes["test-namespace"]))
}

func TestDeleteRoute(t *testing.T) {
	route := domain.Route{Metadata: domain.Metadata{Namespace: "test-namespace", Name: "route-one"}}
	httpExecutor := newFakeHttpExecutor(nil, 200)
	paasMediation, e := url.Parse("http://paas-mediation:8080")
	if e != nil {
		panic(e)
	}
	paasClient := createPaasClientWithRouteCache(httpExecutor, paasMediation)
	(*paasClient.cache.routesCache.routes["test-namespace"])[route.CacheKey()] = route

	err := paasClient.DeleteRoute(context.Background(), &route)
	if err != nil {
		panic(err)
	}
	assertResult(So(httpExecutor.isCreateSecureRequestMethodCalled, ShouldBeTrue))
	assertResult(So(httpExecutor.requestUrl, ShouldEqual, "http://paas-mediation:8080/api/v2/namespaces/test-namespace/routes/route-one"))
	assert.Equal(t, 0, len(*paasClient.cache.routesCache.routes["test-namespace"]))
}

func TestDeleteRoute_RemovesRouteByKindCacheKey(t *testing.T) {
	namespace := "test-namespace"
	routeName := "cloud-administrator"
	httpRoute := domain.Route{
		Metadata: domain.Metadata{Kind: domain.RouteKindHTTP, Name: routeName, Namespace: namespace},
	}
	grpcRoute := domain.Route{
		Metadata: domain.Metadata{Kind: domain.RouteKindGRPC, Name: routeName, Namespace: namespace},
	}

	httpExecutor := newFakeHttpExecutor(nil, 200)
	paasMediation, e := url.Parse("http://paas-mediation:8080")
	if e != nil {
		panic(e)
	}
	paasClient := createPaasClientWithRouteCache(httpExecutor, paasMediation)
	routesMap := *paasClient.cache.routesCache.routes[namespace]
	routesMap[httpRoute.CacheKey()] = httpRoute
	routesMap[grpcRoute.CacheKey()] = grpcRoute

	err := paasClient.DeleteRoute(context.Background(), &httpRoute)
	assert.NoError(t, err)
	assert.Len(t, routesMap, 1)
	_, httpStillPresent := routesMap[httpRoute.CacheKey()]
	_, grpcStillPresent := routesMap[grpcRoute.CacheKey()]
	assert.False(t, httpStillPresent)
	assert.True(t, grpcStillPresent)
}

func createPaasClientWithRouteCache(httpExecutor *fakeHttpExecutor, gateway *url.URL) *PaasMediationClient {
	paasClient := &PaasMediationClient{httpExecutor: httpExecutor, PaasMediationAddress: gateway}
	initialRoutes := make(map[string]*map[string]domain.Route)
	initialNamespace := make(map[string]domain.Route)
	initialRoutes["test-namespace"] = &initialNamespace
	paasClient.cache = &CompositeCache{
		routesCache: &RoutesCache{
			mutex:  &sync.RWMutex{},
			routes: initialRoutes,
		},
	}
	return paasClient
}

func TestBuildURL(t *testing.T) {
	namespace := "test-namespace"
	resource := "routes"
	resourceName := "route-one"
	paasMediation, e := url.Parse("http://paas-mediation:8080")
	if e != nil {
		panic(e)
	}
	paasClient := &PaasMediationClient{PaasMediationAddress: paasMediation}
	_, err := paasClient.buildUrl(context.Background(), namespace, "", "")
	assertResult(So(err, ShouldNotBeNil))

	requestedUrl, err := paasClient.buildUrl(context.Background(), namespace, resource, "")
	assertResult(So(err, ShouldBeNil))
	assertResult(So(requestedUrl, ShouldEqual, "http://paas-mediation:8080/api/v2/namespaces/test-namespace/routes"))

	requestedUrl, err = paasClient.buildUrl(context.Background(), namespace, resource, resourceName)
	assertResult(So(err, ShouldBeNil))
	assertResult(So(requestedUrl, ShouldEqual, "http://paas-mediation:8080/api/v2/namespaces/test-namespace/routes/route-one"))

}

func TestSyncingCache(t *testing.T) {
	paasClient := &PaasMediationClient{}

	initialRoutes := make(map[string]*map[string]domain.Route)
	initialRoutesNamespace := make(map[string]domain.Route)
	initialRoutes["test-namespace"] = &initialRoutesNamespace
	routesChannel := make(chan []byte, 50)

	initialServices := make(map[string]*map[string]domain.Service)
	initialServicesNamespace := make(map[string]domain.Service)
	initialServices["test-namespace"] = &initialServicesNamespace
	servicesChannel := make(chan []byte, 50)

	initialConfigMaps := make(map[string]*map[string]domain.Configmap)
	initialConfigMapsNamespace := make(map[string]domain.Configmap)
	initialConfigMaps["test-namespace"] = &initialConfigMapsNamespace
	configMapsChannel := make(chan []byte, 50)

	paasClient.cache = &CompositeCache{
		routesCache: &RoutesCache{
			mutex:  &sync.RWMutex{},
			routes: initialRoutes,
			bus:    routesChannel,
		},
		servicesCache: &ServicesCache{
			mutex:    &sync.RWMutex{},
			services: initialServices,
			bus:      servicesChannel,
		},
		configMapsCache: &ConfigMapsCache{
			mutex:      &sync.RWMutex{},
			configMaps: initialConfigMaps,
			bus:        configMapsChannel,
		},
	}

	paasClient.StartSyncingCache(context.Background())
	routesChannel <- []byte("{\"type\":\"ADDED\",\"object\":{\"metadata\":{\"kind\":\"Route\",\"name\":\"domain-resolver-frontend\",\"namespace\":\"test-namespace\",\"annotations\":{\"kubectl.kubernetes.io/last-applied-configuration\":\"{\\\"apiVersion\\\":\\\"extensions/v1beta1\\\",\\\"kind\\\":\\\"Ingress\\\",\\\"metadata\\\":{\\\"annotations\\\":{\\\"netcracker.cloud/tenant.service.show.description\\\":\\\"domain-resolver-frontend\\\",\\\"netcracker.cloud/tenant.service.show.name\\\":\\\"Domain resolver frontend\\\",\\\"netcracker.cloud/tenant.service.tenant.id\\\":\\\"GENERAL\\\"},\\\"name\\\":\\\"domain-resolver-frontend\\\",\\\"namespace\\\":\\\"test-namespace\\\"},\\\"spec\\\":{\\\"rules\\\":[{\\\"host\\\":\\\"domain-resolver-frontend-test-namespace.cloud.qubership.org\\\",\\\"http\\\":{\\\"paths\\\":[{\\\"backend\\\":{\\\"serviceName\\\":\\\"domain-resolver-frontend\\\",\\\"servicePort\\\":\\\"web\\\"},\\\"path\\\":\\\"/\\\"}]}}]}}\\n\",\"netcracker.cloud/tenant.service.show.description\":\"domain-resolver-frontend\",\"netcracker.cloud/tenant.service.show.name\":\"Domain resolver frontend\",\"netcracker.cloud/tenant.service.tenant.id\":\"GENERAL\"}},\"spec\":{\"host\":\"domain-resolver-frontend-test-namespace.cloud.qubership.org\",\"path\":\"/\",\"to\":{\"name\":\"domain-resolver-frontend\"},\"port\":{\"targetPort\":0}}}}")
	servicesChannel <- []byte("{\"type\":\"ADDED\",\"object\":{\"metadata\":{\"kind\":\"Service\",\"name\":\"public-gateway-service\",\"namespace\":\"test-namespace\",\"annotations\":{\"kubectl.kubernetes.io/last-applied-configuration\":\"{\\\"apiVersion\\\":\\\"v1\\\",\\\"kind\\\":\\\"Service\\\",\\\"metadata\\\":{\\\"annotations\\\":{\\\"netcracker.cloud/start.stage\\\":\\\"1\\\",\\\"netcracker.cloud/tenant.service.alias.prefix\\\":\\\"public-gateway\\\",\\\"netcracker.cloud/tenant.service.show.description\\\":\\\"Api Gateway to access public API\\\",\\\"netcracker.cloud/tenant.service.show.name\\\":\\\"Public Gateway\\\"},\\\"name\\\":\\\"public-gateway-service\\\",\\\"namespace\\\":\\\"test-namespace\\\"},\\\"spec\\\":{\\\"ports\\\":[{\\\"name\\\":\\\"web\\\",\\\"port\\\":8080,\\\"targetPort\\\":8080}],\\\"selector\\\":{\\\"name\\\":\\\"public-frontend-gateway\\\"}}}\\n\",\"netcracker.cloud/start.stage\":\"1\",\"netcracker.cloud/tenant.service.alias.prefix\":\"public-gateway\",\"netcracker.cloud/tenant.service.show.description\":\"Api Gateway to access public API\",\"netcracker.cloud/tenant.service.show.name\":\"Public Gateway\"}},\"spec\":{\"ports\":[{\"name\":\"web\",\"protocol\":\"TCP\",\"port\":8080,\"targetPort\":8080}],\"selector\":{\"name\":\"public-frontend-gateway\"},\"clusterIP\":\"172.31.107.233\",\"type\":\"ClusterIP\"}}}")
	configMapsChannel <- []byte("{\"type\":\"ADDED\",\"object\":{\"metadata\":{\"kind\":\"ConfigMap\",\"name\":\"tenant-manager-configs\",\"namespace\":\"test-namespace\",\"annotations\":{\"kubectl.kubernetes.io/last-applied-configuration\":\"{\\\"apiVersion\\\":\\\"v1\\\",\\\"data\\\":{\\\"common-external-routes.json\\\":\\\"[\\\"localhost:4200\\\"]},\\\"kind\\\":\\\"ConfigMap\\\",\\\"metadata\\\":{\\\"annotations\\\":{},\\\"name\\\":\\\"tenant-manager-configs\\\",\\\"namespace\\\":\\\"test-namespace\\\"}}\\n\"}},\"data\":{\"common-external-routes.json\":\"[\\\"localhost:4200\\\"]\"}}}")
	configMapsChannel <- []byte("{\"type\":\"ADDED\",\"object\":{\"metadata\":{\"kind\":\"ConfigMap\",\"name\":\"baseline-version\",\"namespace\":\"test-namespace\",\"annotations\":{\"kubectl.kubernetes.io/last-applied-configuration\":\"{\\\"apiVersion\\\":\\\"v1\\\",\\\"data\\\":{\\\"common-external-routes.json\\\":\\\"[\\\"localhost:4200\\\"]},\\\"kind\\\":\\\"ConfigMap\\\",\\\"metadata\\\":{\\\"annotations\\\":{},\\\"name\\\":\\\"baseline-version\\\",\\\"namespace\\\":\\\"test-namespace\\\"}}\\n\"}},\"data\":{\"common-external-routes.json\":\"[\\\"localhost:4200\\\"]\"}}}")
	configMapsChannel <- []byte("{\"type\":\"ADDED\",\"object\":{\"metadata\":{\"kind\":\"ConfigMap\",\"name\":\"junk-config-map\",\"namespace\":\"test-namespace\",\"annotations\":{\"kubectl.kubernetes.io/last-applied-configuration\":\"{\\\"apiVersion\\\":\\\"v1\\\",\\\"data\\\":{\\\"common-external-routes.json\\\":\\\"[\\\"localhost:4200\\\"]},\\\"kind\\\":\\\"ConfigMap\\\",\\\"metadata\\\":{\\\"annotations\\\":{},\\\"name\\\":\\\"junk-config-map\\\",\\\"namespace\\\":\\\"test-namespace\\\"}}\\n\"}},\"data\":{\"common-external-routes.json\":\"[\\\"localhost:4200\\\"]\"}}}")
	time.Sleep(5 * time.Second)

	assert.Equal(t, "domain-resolver-frontend", (*paasClient.cache.routesCache.routes["test-namespace"])[domain.Route{Metadata: domain.Metadata{Kind: domain.RouteKindNative, Name: "domain-resolver-frontend"}}.CacheKey()].Metadata.Name)
	assert.Equal(t, "public-gateway-service", (*paasClient.cache.servicesCache.services["test-namespace"])["public-gateway-service"].Metadata.Name)
	assert.Equal(t, "tenant-manager-configs", (*paasClient.cache.configMapsCache.configMaps["test-namespace"])["tenant-manager-configs"].Metadata.Name)
	assert.Equal(t, "baseline-version", (*paasClient.cache.configMapsCache.configMaps["test-namespace"])["baseline-version"].Metadata.Name)
	assert.NotContains(t, *paasClient.cache.configMapsCache.configMaps["test-namespace"], "junk-config-map")
}

func TestSyncingCacheWithError(t *testing.T) {
	routesChannel := make(chan []byte, 50)

	routeUpd := CommonUpdateStr{updateCacheWithPanic, RouteUpdate{}, routesChannel, make(chan time.Time)}

	go func() {
		for {
			routesChannel <- []byte("{\"type\":\"ADDED\",\"object\":{\"metadata\":{\"kind\":\"Route\",\"name\":\"domain-resolver-frontend\",\"namespace\":\"test-namespace-no\",\"annotations\":{\"kubectl.kubernetes.io/last-applied-configuration\":\"{\\\"apiVersion\\\":\\\"extensions/v1beta1\\\",\\\"kind\\\":\\\"Ingress\\\",\\\"metadata\\\":{\\\"annotations\\\":{\\\"netcracker.cloud/tenant.service.show.description\\\":\\\"domain-resolver-frontend\\\",\\\"netcracker.cloud/tenant.service.show.name\\\":\\\"Domain resolver frontend\\\",\\\"netcracker.cloud/tenant.service.tenant.id\\\":\\\"GENERAL\\\"},\\\"name\\\":\\\"domain-resolver-frontend\\\",\\\"namespace\\\":\\\"test-namespace\\\"},\\\"spec\\\":{\\\"rules\\\":[{\\\"host\\\":\\\"domain-resolver-frontend-test-namespace.cloud.qubership.org\\\",\\\"http\\\":{\\\"paths\\\":[{\\\"backend\\\":{\\\"serviceName\\\":\\\"domain-resolver-frontend\\\",\\\"servicePort\\\":\\\"web\\\"},\\\"path\\\":\\\"/\\\"}]}}]}}\\n\",\"netcracker.cloud/tenant.service.show.description\":\"domain-resolver-frontend\",\"netcracker.cloud/tenant.service.show.name\":\"Domain resolver frontend\",\"netcracker.cloud/tenant.service.tenant.id\":\"GENERAL\"}},\"spec\":{\"host\":\"domain-resolver-frontend-test-namespace.cloud.qubership.org\",\"path\":\"/\",\"to\":{\"name\":\"domain-resolver-frontend\"},\"port\":{\"targetPort\":0}}}}")
		}
	}()

	assert.Panics(t, func() {
		syncingCacheInternal(context.Background(), routeUpd, time.Second)
	})
}

func TestFilterRequiredConfigMaps(t *testing.T) {
	assert.True(t, FilterRequiredConfigMaps("tenant-manager-configs"))
	assert.True(t, FilterRequiredConfigMaps("baseline-version"))
	assert.False(t, FilterRequiredConfigMaps("junk-config-map"))
}

func strPtr(s string) *string               { return &s }
func portPtr(i int32) *gatewayv1.PortNumber { p := gatewayv1.PortNumber(i); return &p }

func TestConvertHTTPRoutes_BasicAndEdgeCases(t *testing.T) {
	r := gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "http-one",
			Namespace:   "ns",
			Annotations: map[string]string{"a": "b"},
		},
		Spec: gatewayv1.HTTPRouteSpec{
			Hostnames: []gatewayv1.Hostname{"host.example"},
			Rules: []gatewayv1.HTTPRouteRule{
				{
					Matches: []gatewayv1.HTTPRouteMatch{
						{Path: &gatewayv1.HTTPPathMatch{Value: strPtr("/foo")}},
					},
					BackendRefs: []gatewayv1.HTTPBackendRef{
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "svc-a", Port: portPtr(8080)}}},
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "svc-b"}}},
					},
				},
			},
		},
	}

	rNoHost := gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{Name: "http-two", Namespace: "ns"},
		Spec: gatewayv1.HTTPRouteSpec{
			Rules: []gatewayv1.HTTPRouteRule{{
				Matches:     []gatewayv1.HTTPRouteMatch{{}},
				BackendRefs: []gatewayv1.HTTPBackendRef{{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "svc-c", Port: portPtr(80)}}}},
			}},
		},
	}

	got := convertHTTPRoutes([]gatewayv1.HTTPRoute{r, rNoHost})

	assert.Equal(t, 3, len(got))

	assert.Equal(t, "host.example", got[0].Spec.Host)
	assert.Equal(t, "/foo", got[0].Spec.Path)
	assert.Equal(t, "svc-a", got[0].Spec.Service.Name)
	assert.Equal(t, int32(8080), got[0].Spec.Port.TargetPort)
	assert.Equal(t, "http-one", got[0].Metadata.Name)
	assert.Equal(t, domain.RouteKindHTTP, got[0].Metadata.Kind)
	assert.Equal(t, "ns", got[0].Metadata.Namespace)
	assert.Equal(t, "b", got[0].Metadata.Annotations["a"])

	assert.Equal(t, "svc-b", got[1].Spec.Service.Name)
	assert.Equal(t, int32(8080), got[1].Spec.Port.TargetPort)

	assert.Equal(t, "", got[2].Spec.Host)
	assert.Equal(t, "svc-c", got[2].Spec.Service.Name)
	assert.Equal(t, int32(80), got[2].Spec.Port.TargetPort)
}

func TestConvertGRPCRoutes_Basic(t *testing.T) {
	gr := gatewayv1.GRPCRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "grpc-one",
			Namespace: "ns",
		},
		Spec: gatewayv1.GRPCRouteSpec{
			Hostnames: []gatewayv1.Hostname{"api.example"},
			Rules: []gatewayv1.GRPCRouteRule{
				{
					BackendRefs: []gatewayv1.GRPCBackendRef{
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "svc-x", Port: portPtr(9090)}}},
					},
				},
			},
		},
	}

	got := convertGRPCRoutes([]gatewayv1.GRPCRoute{gr})

	assert.Equal(t, 1, len(got))
	assert.Equal(t, "api.example", got[0].Spec.Host)
	assert.Equal(t, "/", got[0].Spec.Path)
	assert.Equal(t, "svc-x", got[0].Spec.Service.Name)
	assert.Equal(t, int32(9090), got[0].Spec.Port.TargetPort)
	assert.Equal(t, "grpc-one", got[0].Metadata.Name)
	assert.Equal(t, domain.RouteKindGRPC, got[0].Metadata.Kind)
	assert.Equal(t, "ns", got[0].Metadata.Namespace)
}

func updateCacheWithPanic(ctx context.Context, i interface{}) {
	panic("Panic for updating cache")
}

func assertResult(isValid bool, errorMessage string) {
	if !isValid {
		panic(errorMessage)
	}
}

type routesTestData struct {
	namespace        string
	paasMediation    *url.URL
	regularRoutes    []domain.Route
	httpRoutes       []gatewayv1.HTTPRoute
	grpcRoutes       []gatewayv1.GRPCRoute
	regularRoutesUrl string
	httpRoutesUrl    string
	grpcRoutesUrl    string
}

func prepareRoutesTestData() routesTestData {
	namespace := "test-namespace"
	paasMediation, e := url.Parse("http://paas-mediation:8080")
	if e != nil {
		panic(e)
	}

	// Create regular routes
	regularRoute := domain.Route{
		Metadata: domain.Metadata{Name: "regular-route", Namespace: namespace},
		Spec:     domain.RouteSpec{Host: "regular.example.com"},
	}
	regularRoutes := []domain.Route{regularRoute}

	// Create HTTP routes
	httpRoute := gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "http-route",
			Namespace: namespace,
		},
		Spec: gatewayv1.HTTPRouteSpec{
			Hostnames: []gatewayv1.Hostname{"http.example.com"},
			Rules: []gatewayv1.HTTPRouteRule{
				{
					Matches: []gatewayv1.HTTPRouteMatch{
						{Path: &gatewayv1.HTTPPathMatch{Value: strPtr("/api")}},
					},
					BackendRefs: []gatewayv1.HTTPBackendRef{
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "svc-http", Port: portPtr(8080)}}},
					},
				},
			},
		},
	}
	httpRoutes := []gatewayv1.HTTPRoute{httpRoute}

	// Create gRPC routes
	grpcRoute := gatewayv1.GRPCRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "grpc-route",
			Namespace: namespace,
		},
		Spec: gatewayv1.GRPCRouteSpec{
			Hostnames: []gatewayv1.Hostname{"grpc.example.com"},
			Rules: []gatewayv1.GRPCRouteRule{
				{
					BackendRefs: []gatewayv1.GRPCBackendRef{
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "svc-grpc", Port: portPtr(9090)}}},
					},
				},
			},
		},
	}
	grpcRoutes := []gatewayv1.GRPCRoute{grpcRoute}

	regularRoutesUrl := "http://paas-mediation:8080/api/v2/namespaces/test-namespace/routes"
	httpRoutesUrl := "http://paas-mediation:8080/api/v2/namespaces/test-namespace/gateway/httproutes"
	grpcRoutesUrl := "http://paas-mediation:8080/api/v2/namespaces/test-namespace/gateway/grpcroutes"

	return routesTestData{
		namespace:        namespace,
		paasMediation:    paasMediation,
		regularRoutes:    regularRoutes,
		httpRoutes:       httpRoutes,
		grpcRoutes:       grpcRoutes,
		regularRoutesUrl: regularRoutesUrl,
		httpRoutesUrl:    httpRoutesUrl,
		grpcRoutesUrl:    grpcRoutesUrl,
	}
}

func TestGetRoutesWithoutCache_WithGatewayApiRoutesWatching(t *testing.T) {
	testData := prepareRoutesTestData()

	// Create mock executor with multiple responses
	mockExecutor := newMultiResponseHttpExecutor()
	mockExecutor.addResponse(testData.regularRoutesUrl, testData.regularRoutes, 200)
	mockExecutor.addResponse(testData.httpRoutesUrl, testData.httpRoutes, 200)
	mockExecutor.addResponse(testData.grpcRoutesUrl, testData.grpcRoutes, 200)

	// Create client with gateway API routes watching enabled
	paasClient := &PaasMediationClient{
		httpExecutor:                   mockExecutor,
		PaasMediationAddress:           testData.paasMediation,
		enableGatewayApiRoutesWatching: true,
	}

	// Call the function
	routes, err := paasClient.getRoutesWithoutCache(context.Background(), testData.namespace)

	// Assertions
	assert.NoError(t, err)
	assert.True(t, mockExecutor.isCreateSecureRequestMethodCalled)
	assert.Equal(t, 3, len(mockExecutor.requestUrls))
	assert.Contains(t, mockExecutor.requestUrls, testData.regularRoutesUrl)
	assert.Contains(t, mockExecutor.requestUrls, testData.httpRoutesUrl)
	assert.Contains(t, mockExecutor.requestUrls, testData.grpcRoutesUrl)

	// Verify all routes are returned
	assert.GreaterOrEqual(t, len(routes), 3, "Should have at least 3 routes (1 regular + 1 HTTP + 1 gRPC)")

	// Verify regular route is present
	foundRegular := false
	for _, route := range routes {
		if route.Metadata.Name == "regular-route" {
			foundRegular = true
			assert.Equal(t, "regular.example.com", route.Spec.Host)
			break
		}
	}
	assert.True(t, foundRegular, "Regular route should be present")

	// Verify HTTP route is converted and present
	foundHTTP := false
	for _, route := range routes {
		if route.Spec.Host == "http.example.com" {
			foundHTTP = true
			assert.Equal(t, "svc-http", route.Spec.Service.Name)
			break
		}
	}
	assert.True(t, foundHTTP, "HTTP route should be converted and present")

	// Verify gRPC route is converted and present
	foundGRPC := false
	for _, route := range routes {
		if route.Spec.Host == "grpc.example.com" {
			foundGRPC = true
			assert.Equal(t, "svc-grpc", route.Spec.Service.Name)
			break
		}
	}
	assert.True(t, foundGRPC, "gRPC route should be converted and present")
}

func TestGetRoutesWithoutCache_WithoutGatewayApiRoutesWatching(t *testing.T) {
	testData := prepareRoutesTestData()

	// Create mock executor - only regular routes should be requested
	mockExecutor := newMultiResponseHttpExecutor()
	mockExecutor.addResponse(testData.regularRoutesUrl, testData.regularRoutes, 200)
	// HTTP and gRPC routes are set up but should NOT be requested when flag is disabled
	mockExecutor.addResponse(testData.httpRoutesUrl, testData.httpRoutes, 200)
	mockExecutor.addResponse(testData.grpcRoutesUrl, testData.grpcRoutes, 200)

	// Create client with gateway API routes watching DISABLED
	paasClient := &PaasMediationClient{
		httpExecutor:                   mockExecutor,
		PaasMediationAddress:           testData.paasMediation,
		enableGatewayApiRoutesWatching: false,
	}

	// Call the function
	routes, err := paasClient.getRoutesWithoutCache(context.Background(), testData.namespace)

	// Assertions
	assert.NoError(t, err)
	assert.True(t, mockExecutor.isCreateSecureRequestMethodCalled)
	// Should only make 1 request (for regular routes)
	assert.Equal(t, 1, len(mockExecutor.requestUrls))
	assert.Contains(t, mockExecutor.requestUrls, testData.regularRoutesUrl)
	// Should NOT request HTTP or gRPC routes
	assert.NotContains(t, mockExecutor.requestUrls, testData.httpRoutesUrl)
	assert.NotContains(t, mockExecutor.requestUrls, testData.grpcRoutesUrl)

	// Verify only regular routes are returned
	assert.Equal(t, 1, len(routes), "Should have only 1 regular route")

	// Verify regular route is present
	foundRegular := false
	for _, route := range routes {
		if route.Metadata.Name == "regular-route" {
			foundRegular = true
			assert.Equal(t, "regular.example.com", route.Spec.Host)
			break
		}
	}
	assert.True(t, foundRegular, "Regular route should be present")

	// Verify HTTP route is NOT present
	foundHTTP := false
	for _, route := range routes {
		if route.Spec.Host == "http.example.com" {
			foundHTTP = true
			break
		}
	}
	assert.False(t, foundHTTP, "HTTP route should NOT be present when flag is disabled")

	// Verify gRPC route is NOT present
	foundGRPC := false
	for _, route := range routes {
		if route.Spec.Host == "grpc.example.com" {
			foundGRPC = true
			break
		}
	}
	assert.False(t, foundGRPC, "gRPC route should NOT be present when flag is disabled")
}

// fakePaasMediation serves empty resource lists over HTTP and accepts websocket watches on the paths the client
// uses when it addresses paas-mediation directly, i.e. without the internal-gateway /paas-mediation prefix.
func fakePaasMediation(t *testing.T) (*url.URL, func() []string) {
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/watchapi/") {
			conn, err := (&websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}).Upgrade(w, r, nil)
			if err == nil {
				defer conn.Close()
				_, _, _ = conn.ReadMessage()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL)
	require.NoError(t, err)
	return base, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), paths...) }
}

func newDirectClient(t *testing.T, enableGatewayRoutes bool) (*PaasMediationClient, func() []string) {
	t.Setenv(security.M2MAuthModeEnv, string(security.M2MAuthModeLegacy))
	configloader.Init(configloader.EnvPropertySource())
	base, paths := fakePaasMediation(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return NewClient(ctx, base, "test-namespace", enableGatewayRoutes), paths
}

func TestNewClient_PanicsWithoutAddress(t *testing.T) {
	assert.Panics(t, func() { NewClient(context.Background(), nil, "test-namespace", false) })
}

func TestNewClient_RequestsPaasMediationWithoutGatewayPrefix(t *testing.T) {
	client, paths := newDirectClient(t, true)

	assert.NotNil(t, client.cache)
	assert.Equal(t, "test-namespace", client.Namespace)
	assert.ElementsMatch(t, []string{
		"/api/v2/namespaces/test-namespace/routes",
		"/api/v2/namespaces/test-namespace/services",
		"/api/v2/namespaces/test-namespace/configmaps",
		"/api/v2/namespaces/test-namespace/gateway/httproutes",
		"/api/v2/namespaces/test-namespace/gateway/grpcroutes",
	}, httpPaths(paths()))
	assert.Eventually(t, func() bool {
		return len(watchPaths(paths())) == 5
	}, 5*time.Second, 50*time.Millisecond)
	assert.ElementsMatch(t, []string{
		"/watchapi/v2/namespaces/test-namespace/routes",
		"/watchapi/v2/namespaces/test-namespace/gateway/httproutes",
		"/watchapi/v2/namespaces/test-namespace/gateway/grpcroutes",
		"/watchapi/v2/namespaces/test-namespace/services",
		"/watchapi/v2/namespaces/test-namespace/configmaps",
	}, watchPaths(paths()))
}

func TestGetServicesAndConfigMaps_UnknownNamespaceStartsWatchAtPaasMediation(t *testing.T) {
	client, paths := newDirectClient(t, false)

	_, err := client.GetServices(context.Background(), "other-namespace")
	assert.Error(t, err)
	_, err = client.GetConfigMaps(context.Background(), "other-namespace")
	assert.Error(t, err)

	assert.Contains(t, watchPaths(paths()), "/watchapi/v2/namespaces/other-namespace/services")
	assert.Contains(t, watchPaths(paths()), "/watchapi/v2/namespaces/other-namespace/configmaps")
}

func httpPaths(all []string) []string  { return filterPaths(all, false) }
func watchPaths(all []string) []string { return filterPaths(all, true) }

func filterPaths(all []string, watch bool) []string {
	var result []string
	for _, p := range all {
		if strings.HasPrefix(p, "/watchapi/") == watch {
			result = append(result, p)
		}
	}
	return result
}

func TestRetryDelay_GrowsFromShortPauseAndIsCapped(t *testing.T) {
	assert.Equal(t, 200*time.Millisecond, retryDelay(0))
	assert.Equal(t, 400*time.Millisecond, retryDelay(1))
	assert.Equal(t, 800*time.Millisecond, retryDelay(2))
	assert.Equal(t, 1600*time.Millisecond, retryDelay(3))
	assert.Equal(t, 3200*time.Millisecond, retryDelay(4))
	assert.Equal(t, retryMaxDelay, retryDelay(5))
	assert.Equal(t, retryMaxDelay, retryDelay(1000))
}

func TestRetryDelay_TotalWaitKeepsAboutOneMinuteBudget(t *testing.T) {
	var total time.Duration
	for i := 0; i < attempts-1; i++ {
		total += retryDelay(i)
	}
	assert.GreaterOrEqual(t, total, 55*time.Second)
	assert.LessOrEqual(t, total, 70*time.Second)
}

// flakyHttpExecutor answers 503 until failures are used up, then 200 with an empty list.
type flakyHttpExecutor struct {
	failures int
	calls    int
}

func (e *flakyHttpExecutor) doRequest(_ context.Context, _, _ string, _ []byte) (*fasthttp.Response, error) {
	e.calls++
	resp := fasthttp.AcquireResponse()
	if e.calls <= e.failures {
		resp.SetStatusCode(fasthttp.StatusServiceUnavailable)
		return resp, nil
	}
	resp.SetStatusCode(fasthttp.StatusOK)
	resp.SetBody([]byte("[]"))
	return resp, nil
}

func TestPerformRequestWithRetry_RecoversQuicklyAfterShortOutage(t *testing.T) {
	executor := &flakyHttpExecutor{failures: 2}
	client := &PaasMediationClient{httpExecutor: executor}
	var result []domain.Route

	start := time.Now()
	err := client.performRequestWithRetry(context.Background(), "http://paas-mediation:8080/x", fasthttp.MethodGet, nil, fasthttp.StatusOK, &result)

	assert.NoError(t, err)
	assert.Equal(t, 3, executor.calls)
	// two failures cost 200ms + 400ms; a fixed 5s pause would have taken 10s
	assert.Less(t, time.Since(start), 3*time.Second)
}

type failingHttpExecutor struct {
	calls int
}

func (e *failingHttpExecutor) doRequest(_ context.Context, _, _ string, _ []byte) (*fasthttp.Response, error) {
	e.calls++
	return nil, assert.AnError
}

func TestPerformRequestWithRetry_ReturnsLastErrorWhenRetriesExhausted(t *testing.T) {
	previous := attempts
	attempts = 3
	t.Cleanup(func() { attempts = previous })

	executor := &failingHttpExecutor{}
	client := &PaasMediationClient{httpExecutor: executor}
	var result []domain.Route

	err := client.performRequestWithRetry(context.Background(), "http://paas-mediation:8080/x", fasthttp.MethodGet, nil, fasthttp.StatusOK, &result)

	require.Error(t, err)
	assert.Equal(t, 3, executor.calls)
}

// slowHttpExecutor answers every request with an empty list after delay, or with 404 for the urls in notFound.
type slowHttpExecutor struct {
	delay    time.Duration
	notFound map[string]bool
	mu       sync.Mutex
	urls     []string
}

func (e *slowHttpExecutor) doRequest(_ context.Context, url, _ string, _ []byte) (*fasthttp.Response, error) {
	e.mu.Lock()
	e.urls = append(e.urls, url)
	e.mu.Unlock()
	time.Sleep(e.delay)
	resp := fasthttp.AcquireResponse()
	if e.notFound[url] {
		resp.SetStatusCode(fasthttp.StatusNotFound)
		return resp, nil
	}
	resp.SetStatusCode(fasthttp.StatusOK)
	resp.SetBody([]byte("[]"))
	return resp, nil
}

func TestGetRoutesWithoutCache_FetchesAllKindsInParallel(t *testing.T) {
	address, err := url.Parse("http://paas-mediation:8080")
	require.NoError(t, err)
	executor := &slowHttpExecutor{delay: 300 * time.Millisecond}
	client := &PaasMediationClient{PaasMediationAddress: address, httpExecutor: executor, enableGatewayApiRoutesWatching: true}

	start := time.Now()
	routes, err := client.getRoutesWithoutCache(context.Background(), "test-namespace")

	require.NoError(t, err)
	assert.Empty(t, routes)
	assert.ElementsMatch(t, []string{
		"http://paas-mediation:8080/api/v2/namespaces/test-namespace/routes",
		"http://paas-mediation:8080/api/v2/namespaces/test-namespace/gateway/httproutes",
		"http://paas-mediation:8080/api/v2/namespaces/test-namespace/gateway/grpcroutes",
	}, executor.urls)
	// three sequential requests would take 900ms
	assert.Less(t, time.Since(start), 700*time.Millisecond)
}

func TestGetRoutesWithoutCache_OnlyRoutesWhenGatewayApiDisabled(t *testing.T) {
	address, err := url.Parse("http://paas-mediation:8080")
	require.NoError(t, err)
	executor := &slowHttpExecutor{}
	client := &PaasMediationClient{PaasMediationAddress: address, httpExecutor: executor}

	_, err = client.getRoutesWithoutCache(context.Background(), "test-namespace")

	require.NoError(t, err)
	assert.Equal(t, []string{"http://paas-mediation:8080/api/v2/namespaces/test-namespace/routes"}, executor.urls)
}

func TestGetRoutesWithoutCache_RejectsEmptyNamespace(t *testing.T) {
	address, err := url.Parse("http://paas-mediation:8080")
	require.NoError(t, err)
	client := &PaasMediationClient{PaasMediationAddress: address, httpExecutor: &slowHttpExecutor{}}

	_, err = client.getRoutesWithoutCache(context.Background(), "")

	assert.Error(t, err)
}

func TestBuildURL_DoesNotDoubleSlashForAddressWithTrailingSlash(t *testing.T) {
	for _, address := range []string{
		"http://paas-mediation:8080",
		"http://paas-mediation:8080/",
		"http://paas-mediation:8080//",
	} {
		paasMediation, err := url.Parse(address)
		require.NoError(t, err)
		paasClient := &PaasMediationClient{PaasMediationAddress: paasMediation}

		requestedUrl, err := paasClient.buildUrl(context.Background(), "test-namespace", "routes", "route-one")

		require.NoError(t, err, address)
		assert.Equal(t, "http://paas-mediation:8080/api/v2/namespaces/test-namespace/routes/route-one", requestedUrl, address)
	}
}

func testPaasMediationAddress() *url.URL {
	address, err := url.Parse("http://paas-mediation:8080")
	if err != nil {
		panic(err)
	}
	return address
}
