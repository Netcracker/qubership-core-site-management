package synchronizer

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/domain"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/exceptions"
	pmClient "github.com/netcracker/qubership-core-site-management/site-management-service/v2/paasMediationClient"
	mdomain "github.com/netcracker/qubership-core-site-management/site-management-service/v2/paasMediationClient/domain"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/tm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

type annotatedRoutesDaoStub struct {
	routeManagerDao
	err       error
	findCalls int
	tenantIDs []string
}

func (s *annotatedRoutesDaoStub) FindByTenantId(_ context.Context, tenantId string) (*domain.TenantDns, error) {
	s.findCalls++
	s.tenantIDs = append(s.tenantIDs, tenantId)
	return nil, s.err
}

type annotatedRoutesTenantClientStub struct {
	tenantManagerClient
	tenant *tm.Tenant
}

func (s *annotatedRoutesTenantClientStub) GetTenantByExternalId(context.Context, string) (*tm.Tenant, error) {
	return s.tenant, nil
}

// A tenant found by external ID in tenant-manager but missing or failing in the database must not panic
// when its status is actualized.
func TestGetAnnotatedRoutesForTenant_ExternalIdFallbackWithFindErrors(t *testing.T) {
	const tenantObjectID = "tenant-object-id"
	externalID := "external-id"
	tests := []struct {
		name          string
		findErr       error
		ignoreMissing bool
	}{
		{
			name:    "tenant not found",
			findErr: exceptions.NewTenantNotFoundError(tenantObjectID),
		},
		{
			name:    "database error",
			findErr: errors.New("database unavailable"),
		},
		{
			name:          "tenant not found with ignoreMissing",
			findErr:       exceptions.NewTenantNotFoundError(tenantObjectID),
			ignoreMissing: true,
		},
	}

	gateway, err := url.Parse("http://internal-gateway:8080")
	require.NoError(t, err)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dao := &annotatedRoutesDaoStub{err: tt.findErr}
			sync := &Synchronizer{
				dao: dao,
				tenantClient: &annotatedRoutesTenantClientStub{tenant: &tm.Tenant{
					ObjectId:   tenantObjectID,
					ExternalId: externalID,
					TenantName: "tenant-name",
					Status:     domain.Active,
				}},
				pmClient: pmClient.NewTestPaasMediationClientWithCaches(
					gateway, "test-namespace", &pmClient.TestHTTPExecutor{StatusCode: fasthttp.StatusOK}),
			}
			data := &domain.TenantData{
				TenantId:      &externalID,
				Site:          defaultNamespace,
				Protocol:      "https",
				IgnoreMissing: tt.ignoreMissing,
			}

			var (
				routes *[]mdomain.CustomService
				gotErr error
			)
			require.NotPanics(t, func() {
				routes, gotErr = sync.GetAnnotatedRoutesForTenant(context.Background(), data)
			})
			assert.Equal(t, 2, dao.findCalls)
			assert.Equal(t, []string{externalID, tenantObjectID}, dao.tenantIDs)

			if tt.ignoreMissing {
				require.NoError(t, gotErr)
				require.NotNil(t, routes)
				assert.Empty(t, *routes)
			} else {
				require.Error(t, gotErr)
				assert.Equal(t, tt.findErr, gotErr)
				assert.Nil(t, routes)
			}
		})
	}
}
