package pg

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	_ "github.com/jackc/pgx/v5/stdlib"
	dbaasbase "github.com/netcracker/qubership-core-lib-go-dbaas-base-client/v3"
	"github.com/netcracker/qubership-core-lib-go-dbaas-base-client/v3/model"
	pgdbaas "github.com/netcracker/qubership-core-lib-go-dbaas-postgres-client/v4"
	"github.com/netcracker/qubership-core-lib-go/v3/configloader"
	"github.com/netcracker/qubership-core-lib-go/v3/security"
	"github.com/netcracker/qubership-core-lib-go/v3/serviceloader"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/domain"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/migration"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/testharness"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
	"github.com/testcontainers/testcontainers-go"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	serviceloader.Register(1, &security.DummyToken{})
	os.Exit(m.Run())
}

type DaoTestSuit struct {
	suite.Suite
	ctx         context.Context
	pgContainer testcontainers.Container
	server      *httptest.Server
}

func TestSuite(t *testing.T) {
	suite.Run(t, new(DaoTestSuit))
}

func (suite *DaoTestSuit) SetupSuite() {
	suite.ctx = context.Background()
	configloader.Init(configloader.EnvPropertySource())
	suite.pgContainer = testharness.PreparePostgres(suite.T(), suite.ctx)
	addr, err := suite.pgContainer.Endpoint(suite.ctx, "")
	if err != nil {
		suite.T().Error(err)
	}

	suite.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/databases") {
			w.WriteHeader(http.StatusOK)
			jsonString := pgDbaasResponseHandler(addr, testharness.PostgresPassword)
			w.Write(jsonString)
		} else {
			http.NotFoundHandler().ServeHTTP(w, r)
		}
	}))
	prepareTestEnvironment(suite.server.URL)
	configloader.Init(configloader.EnvPropertySource())
}

func (suite *DaoTestSuit) TearDownSuite() {
	cleanTestEnvironment()
	err := suite.pgContainer.Terminate(suite.ctx)
	if err != nil {
		suite.T().Fatal(err)
	}
	suite.server.Close()
}

func TestRouteManagerDao_flattenHosts(t *testing.T) {
	allSettings := &[]domain.TenantDns{{TenantId: "",
		Sites: domain.Sites{
			"central": domain.Services{
				"shopping-frontend": domain.AddressList{"ms.com/welcome", "www.ms.com/welcome"},
				"cloud-admin":       domain.AddressList{"cloud-admin.ms.com"},
			},

			"texas": domain.Services{
				"shopping-frontend": domain.AddressList{"ms-texas.com", "www.ms-texas.com"},
				"cloud-admin":       domain.AddressList{"cloud-admin.ms-texas.com"},
			},
		},
	},
	}

	actual := flattenHosts(allSettings)
	expected := utils.New("ms.com")

	if reflect.DeepEqual(actual, expected) {
		t.Fatalf("Actual: %v, Expected: %v", actual, expected)
	}
}

func (suite *DaoTestSuit) TestSetAndFindInitInformation() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	expectedInfo := domain.Init{Initialized: true}
	setErr := dao.SetInitInformation(suite.ctx, expectedInfo)
	assert.Nil(suite.T(), setErr)

	actualInfo, findErr := dao.FindInitInformation(suite.ctx)
	assert.Nil(suite.T(), findErr)
	assert.Equal(suite.T(), &expectedInfo, actualInfo)
	defer truncateTables(dao.pgClient, suite.ctx)
}

func (suite *DaoTestSuit) TestSaveTenant() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	expectedTenant := &domain.TenantDns{TenantId: "1"}
	saveErr := dao.SaveTenant(suite.ctx, expectedTenant)
	assert.Nil(suite.T(), saveErr)
	defer truncateTables(dao.pgClient, suite.ctx)
}

func (suite *DaoTestSuit) TestFindByTenantId() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	tenantId := "tenant-1"
	expectedTenant := &domain.TenantDns{TenantId: tenantId}
	saveErr := dao.SaveTenant(suite.ctx, expectedTenant)
	assert.Nil(suite.T(), saveErr)

	actualTenant, getErr := dao.FindByTenantId(suite.ctx, tenantId)
	assert.Nil(suite.T(), getErr)
	assert.Equal(suite.T(), expectedTenant, actualTenant)
	defer truncateTables(dao.pgClient, suite.ctx)
}

// A database error while reading a tenant is returned as-is and is not reported as a missing tenant.
func (suite *DaoTestSuit) TestFindByTenantId_ExecErrorIsReturned() {
	sqlDB, err := sql.Open("pgx", "postgres://127.0.0.1:1/none?connect_timeout=1")
	suite.Require().NoError(err)
	defer sqlDB.Close()
	dao := NewRouteManager(stubPgClient{db: bun.NewDB(sqlDB, pgdialect.New())})

	actualTenant, getErr := dao.FindByTenantId(suite.ctx, "tenant-1")

	assert.Nil(suite.T(), actualTenant)
	assert.Error(suite.T(), getErr)
	assert.NotContains(suite.T(), getErr.Error(), "is not present in database")
}

func (suite *DaoTestSuit) TestFindAllTenants() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	tenantId1 := "tenant-1"
	saveErr := dao.SaveTenant(suite.ctx, &domain.TenantDns{TenantId: tenantId1})
	assert.Nil(suite.T(), saveErr)

	tenantId2 := "tenant-2"
	saveErr = dao.SaveTenant(suite.ctx, &domain.TenantDns{TenantId: tenantId2})
	assert.Nil(suite.T(), saveErr)

	actualTenants, getErr := dao.FindAll(suite.ctx)
	assert.Nil(suite.T(), getErr)
	assert.Equal(suite.T(), 2, len(*actualTenants))
	defer truncateTables(dao.pgClient, suite.ctx)
}

func (suite *DaoTestSuit) TestUpsertNewEntity() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	tenantId := "tenant"
	expectedTenant := domain.TenantDns{TenantId: tenantId}
	saveErr := dao.Upsert(suite.ctx, expectedTenant)
	assert.Nil(suite.T(), saveErr)

	actualTenant, getErr := dao.FindByTenantId(suite.ctx, tenantId)
	assert.Nil(suite.T(), getErr)
	assert.Equal(suite.T(), &expectedTenant, actualTenant)
	defer truncateTables(dao.pgClient, suite.ctx)
}

func (suite *DaoTestSuit) TestUpsertExistingEntity() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	tenantId := "tenant"
	expectedTenant := domain.TenantDns{TenantId: tenantId}
	saveErr := dao.SaveTenant(suite.ctx, &expectedTenant)
	assert.Nil(suite.T(), saveErr)

	expectedTenant.TenantName = "tenant-name"

	upsErr := dao.Upsert(suite.ctx, expectedTenant)
	assert.Nil(suite.T(), upsErr)
	actualTenant, getErr := dao.FindByTenantId(suite.ctx, tenantId)
	assert.Nil(suite.T(), getErr)
	assert.Equal(suite.T(), &expectedTenant, actualTenant)
	defer truncateTables(dao.pgClient, suite.ctx)
}

func (suite *DaoTestSuit) TestDelete() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	tenantId := "tenant-1"
	expectedTenant := &domain.TenantDns{TenantId: tenantId}
	saveErr := dao.SaveTenant(suite.ctx, expectedTenant)
	assert.Nil(suite.T(), saveErr)

	delErr := dao.Delete(suite.ctx, tenantId)
	assert.Nil(suite.T(), delErr)

	_, getErr := dao.FindByTenantId(suite.ctx, tenantId)
	assert.NotNil(suite.T(), getErr)
	assert.Contains(suite.T(), getErr.Error(), "Tenant tenant-1 is not present in database")
	defer truncateTables(dao.pgClient, suite.ctx)
}

func (suite *DaoTestSuit) TestDeleteIfRemoved_RemovedTenantIsDeleted() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	tenantId := "tenant-1"
	saveErr := dao.SaveTenant(suite.ctx, &domain.TenantDns{TenantId: tenantId, Removed: true})
	assert.Nil(suite.T(), saveErr)

	delErr := dao.DeleteIfRemoved(suite.ctx, tenantId)
	assert.Nil(suite.T(), delErr)

	_, getErr := dao.FindByTenantId(suite.ctx, tenantId)
	assert.NotNil(suite.T(), getErr)
	assert.Contains(suite.T(), getErr.Error(), "Tenant tenant-1 is not present in database")
	defer truncateTables(dao.pgClient, suite.ctx)
}

func (suite *DaoTestSuit) TestDeleteIfRemoved_ExecErrorIsReturned() {
	sqlDB, err := sql.Open("pgx", "postgres://127.0.0.1:1/none?connect_timeout=1")
	assert.Nil(suite.T(), err)
	dao := NewRouteManager(stubPgClient{db: bun.NewDB(sqlDB, pgdialect.New())})

	delErr := dao.DeleteIfRemoved(suite.ctx, "tenant-1")
	assert.Error(suite.T(), delErr)
}

type stubPgClient struct {
	db *bun.DB
}

func (s stubPgClient) GetSqlDb(context.Context) (*sql.DB, error) {
	return s.db.DB, nil
}

func (s stubPgClient) GetBunDb(context.Context) (*bun.DB, error) {
	return s.db, nil
}

func (suite *DaoTestSuit) TestDeleteIfRemoved_RestoredTenantIsKept() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	tenantId := "tenant-1"
	removedTenant := domain.TenantDns{TenantId: tenantId, Removed: true}
	saveErr := dao.SaveTenant(suite.ctx, &removedTenant)
	assert.Nil(suite.T(), saveErr)

	// the tenant is restored after the caller has read it as removed
	restoredTenant := domain.TenantDns{TenantId: tenantId, Active: true, Removed: false}
	upsErr := dao.Upsert(suite.ctx, restoredTenant)
	assert.Nil(suite.T(), upsErr)

	delErr := dao.DeleteIfRemoved(suite.ctx, tenantId)
	assert.Nil(suite.T(), delErr)

	actualTenant, getErr := dao.FindByTenantId(suite.ctx, tenantId)
	assert.Nil(suite.T(), getErr)
	assert.Equal(suite.T(), tenantId, actualTenant.TenantId)
	assert.True(suite.T(), actualTenant.Active)
	assert.False(suite.T(), actualTenant.Removed)
	defer truncateTables(dao.pgClient, suite.ctx)
}

func (suite *DaoTestSuit) TestAddRouteToTenants() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	tenantId := "tenant-1"
	expectedTenant := &domain.TenantDns{TenantId: tenantId, Active: true}
	saveErr := dao.SaveTenant(suite.ctx, expectedTenant)
	assert.Nil(suite.T(), saveErr)

	serviceName := "some-service"
	addErr := dao.AddRouteToTenants(suite.ctx, "host", serviceName)
	assert.Nil(suite.T(), addErr)
	actualTenant, getErr := dao.FindByTenantId(suite.ctx, tenantId)
	assert.Nil(suite.T(), getErr)
	sites := actualTenant.Sites
	defaultSites := sites["default"]
	service := defaultSites[serviceName]
	assert.NotNil(suite.T(), service)
	defer truncateTables(dao.pgClient, suite.ctx)
}

func (suite *DaoTestSuit) TestDeleteRouteFromTenants() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	tenantId := "tenant-1"
	expectedTenant := &domain.TenantDns{TenantId: tenantId, Active: true}
	saveErr := dao.SaveTenant(suite.ctx, expectedTenant)
	assert.Nil(suite.T(), saveErr)

	serviceName := "some-service"
	addErr := dao.AddRouteToTenants(suite.ctx, "host", serviceName)
	assert.Nil(suite.T(), addErr)
	delErr := dao.DeleteRouteFromTenants(suite.ctx, serviceName)
	assert.Nil(suite.T(), delErr)
	actualTenant, getErr := dao.FindByTenantId(suite.ctx, tenantId)
	assert.Nil(suite.T(), getErr)
	sites := actualTenant.Sites
	defaultSites := sites["default"]
	service := defaultSites[serviceName]
	assert.Nil(suite.T(), service)
	defer truncateTables(dao.pgClient, suite.ctx)
}

func (suite *DaoTestSuit) TestFindAllHosts() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	tenantId := "tenant-1"
	expectedTenant := &domain.TenantDns{TenantId: tenantId, Active: true}
	saveErr := dao.SaveTenant(suite.ctx, expectedTenant)
	assert.Nil(suite.T(), saveErr)

	serviceName := "some-service"
	addErr := dao.AddRouteToTenants(suite.ctx, "host", serviceName)
	assert.Nil(suite.T(), addErr)
	set, getErr := dao.FindAllHosts(suite.ctx)
	assert.Nil(suite.T(), getErr)
	assert.NotNil(suite.T(), set)
	assert.True(suite.T(), set.Contains("host"))
	defer truncateTables(dao.pgClient, suite.ctx)
}

// Concurrent upserts of a tenant that does not exist yet must not fail with a duplicate key or concurrent
// modification error: the single INSERT ... ON CONFLICT statement resolves the conflict atomically.
func (suite *DaoTestSuit) TestUpsert_ConcurrentUpsertsOfANewTenant_NoError() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	defer truncateTables(dao.pgClient, suite.ctx)
	tenantId := "tenant-concurrent-upsert"
	const goroutines = 8

	start := make(chan struct{})
	errs := make(chan error, goroutines)
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs <- dao.Upsert(suite.ctx, domain.TenantDns{
				TenantId:   tenantId,
				TenantName: fmt.Sprintf("tenant-%d", i),
				Active:     true,
				Removed:    false,
			})
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)

	for upsertErr := range errs {
		assert.Nil(suite.T(), upsertErr)
	}

	db, err := pgClient.GetBunDb(suite.ctx)
	suite.Require().NoError(err)
	rows, countErr := db.NewSelect().Model((*domain.TenantDns)(nil)).
		Where("tenant_id = ?", tenantId).Count(suite.ctx)
	assert.Nil(suite.T(), countErr)
	assert.Equal(suite.T(), int64(1), rows, "the concurrent upserts must leave exactly one row")

	actualTenant, getErr := dao.FindByTenantId(suite.ctx, tenantId)
	assert.Nil(suite.T(), getErr, "the tenant must exist after the concurrent upserts")
	if getErr == nil {
		assert.True(suite.T(), actualTenant.Active)
		assert.False(suite.T(), actualTenant.Removed)
	}
}

// A database error during the upsert is returned to the caller instead of being swallowed.
func (suite *DaoTestSuit) TestUpsert_ExecErrorIsReturned() {
	sqlDB, err := sql.Open("pgx", "postgres://127.0.0.1:1/none?connect_timeout=1")
	suite.Require().NoError(err)
	defer sqlDB.Close()
	dao := NewRouteManager(stubPgClient{db: bun.NewDB(sqlDB, pgdialect.New())})

	upsertErr := dao.Upsert(suite.ctx, domain.TenantDns{TenantId: "tenant-1", Active: true})

	assert.Error(suite.T(), upsertErr)
}

// A removed tenant is restored while the cleanup of removed tenants deletes it. The upsert is one
// INSERT ... ON CONFLICT statement: it waits for the deleting transaction and inserts the tenant after the
// delete commits, so the restored tenant is not lost.
func (suite *DaoTestSuit) TestUpsert_RowDeletedWhileUpserting_TenantIsInserted() {
	pgClient := suite.createPgClientForTest()
	dao := NewRouteManager(pgClient)
	db, err := pgClient.GetBunDb(suite.ctx)
	assert.Nil(suite.T(), err)
	tenantId := "tenant-race"
	assert.Nil(suite.T(), dao.SaveTenant(suite.ctx, &domain.TenantDns{TenantId: tenantId, Removed: true}))
	defer truncateTables(dao.pgClient, suite.ctx)

	// the cleanup deletes the removed tenant and keeps its transaction open, so the row stays locked
	tx, err := db.BeginTx(suite.ctx, nil)
	assert.Nil(suite.T(), err)
	_, err = tx.NewDelete().Model(&domain.TenantDns{TenantId: tenantId}).WherePK().Where("removed = ?", true).Exec(suite.ctx)
	assert.Nil(suite.T(), err)

	// the restoring upsert conflicts with the row that is still visible and waits for the delete transaction
	upsertDone := make(chan error, 1)
	go func() {
		upsertDone <- dao.Upsert(suite.ctx, domain.TenantDns{TenantId: tenantId, Active: true, Removed: false})
	}()
	waitingForLock := func() bool {
		var waiting int
		row := db.QueryRowContext(suite.ctx, "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()")
		return row.Scan(&waiting) == nil && waiting > 0
	}
	assert.Eventually(suite.T(), waitingForLock, 10*time.Second, 20*time.Millisecond, "the upsert did not wait for the delete transaction")

	// the delete commits, so the waiting upsert inserts the restored tenant
	assert.Nil(suite.T(), tx.Commit())
	select {
	case upsertErr := <-upsertDone:
		assert.Nil(suite.T(), upsertErr)
	case <-time.After(10 * time.Second):
		suite.T().Fatal("the upsert did not finish")
	}

	actualTenant, getErr := dao.FindByTenantId(suite.ctx, tenantId)
	assert.Nil(suite.T(), getErr, "the tenant must exist after the upsert")
	if getErr == nil {
		assert.True(suite.T(), actualTenant.Active)
		assert.False(suite.T(), actualTenant.Removed)
	}
}

func (suite *DaoTestSuit) createPgClientForTest() pgdbaas.PgClient {
	dbPool := dbaasbase.NewDbaaSPool()
	pgDbClient := pgdbaas.NewClient(dbPool)

	pgClient, err := pgDbClient.ServiceDatabase().GetPgClient()
	if err != nil {
		logger.Panicf("Error occurred while creation of pgClient")
	}
	db, err := pgClient.GetBunDb(suite.ctx)
	if err != nil {
		logger.PanicC(suite.ctx, "Can't get connection from dbaas: %v", err)
	}
	err = migration.RunMigration(db, suite.ctx)
	if err != nil {
		logger.PanicC(suite.ctx, "Can't migrate existing schema: %v", err)
	}
	return pgClient
}

func pgDbaasResponseHandler(address, password string) []byte {
	url := fmt.Sprintf("postgresql://%s/%s", address, testharness.PostgresDatabase)
	connectionProperties := map[string]interface{}{
		"password": password,
		"url":      url,
		"username": testharness.PostgresUsername,
		"role":     "admin",
	}
	dbResponse := model.LogicalDb{
		Id:                   "123",
		ConnectionProperties: connectionProperties,
	}
	jsonResponse, _ := json.Marshal(dbResponse)
	return jsonResponse
}

func prepareTestEnvironment(serverUrl string) {
	os.Setenv("dbaas.agent", serverUrl)
	os.Setenv("microservice.namespace", "site-management-namespace")
	os.Setenv("microservice.name", "site-management")
}

func cleanTestEnvironment() {
	os.Unsetenv("dbaas.agent")
}

func truncateTables(pgClient pgdbaas.PgClient, ctx context.Context) {
	db, _ := pgClient.GetBunDb(ctx)
	var init domain.Init
	db.NewTruncateTable().Model(&init).Exec(ctx)
	var result domain.TenantDns
	db.NewTruncateTable().Model(&result).Exec(ctx)
}

type rowsAffectedResult struct {
	n   int64
	err error
}

func (r rowsAffectedResult) LastInsertId() (int64, error) { return 0, nil }
func (r rowsAffectedResult) RowsAffected() (int64, error) { return r.n, r.err }

func TestLogRowsAffected(t *testing.T) {
	assert.NoError(t, logRowsAffected(context.Background(), rowsAffectedResult{n: 1}))
	assert.EqualError(t, logRowsAffected(context.Background(), rowsAffectedResult{err: fmt.Errorf("rows-affected failed")}), "rows-affected failed")
}
