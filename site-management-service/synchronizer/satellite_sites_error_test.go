package synchronizer

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/dao/pg"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/exceptions"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/tm"
	"github.com/stretchr/testify/assert"
	"github.com/uptrace/bun"
)

type failingPgClient struct{}

func (failingPgClient) GetSqlDb(context.Context) (*sql.DB, error) {
	return nil, errors.New("database unavailable")
}

func (failingPgClient) GetBunDb(context.Context) (*bun.DB, error) {
	return nil, errors.New("database unavailable")
}

func TestSatelliteSites_ReturnsDatabaseError(t *testing.T) {
	s := &Synchronizer{
		dao:                    pg.NewRouteManager(failingPgClient{}),
		compositeSatelliteMode: true,
	}

	sites, err := s.satelliteSites(context.Background(), tm.Tenant{
		ObjectId:   "tenant-1",
		DomainName: baselineDomain,
	})

	assert.Error(t, err)
	assert.Nil(t, sites)
}

func TestActiveTenantSites_BaselineReturnsDatabaseError(t *testing.T) {
	s := &Synchronizer{
		dao:                    pg.NewRouteManager(failingPgClient{}),
		compositeSatelliteMode: false,
	}

	sites, err := s.activeTenantSites(context.Background(), tm.Tenant{
		ObjectId:   "tenant-1",
		DomainName: baselineDomain,
	})

	assert.Error(t, err)
	assert.Nil(t, sites)
}

func TestIsTenantNotFoundError(t *testing.T) {
	assert.True(t, isTenantNotFoundError(exceptions.NewTenantNotFoundError("tenant-1")))
	assert.False(t, isTenantNotFoundError(errors.New("database unavailable")))
}
