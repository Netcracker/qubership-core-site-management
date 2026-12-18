# Composite platform tenant route ownership

## Problem

In a composite platform, both the baseline and its satellites run site-management. Tenant-manager publishes the same tenant, including its `domainName`, to every cell.

For a tenant with a non-empty `domainName`, site-management generates a tenant host for each public multitenant service in its namespace:

```text
<netcracker.cloud/tenant.service.alias.prefix>.<domainName>
```

Public services are Kubernetes Services annotated with `netcracker.cloud/tenant.service.alias.prefix`. Without a guard, baseline and satellite generate the same host from the same tenant domain and both try to create an Ingress for it in their own namespace. Ingress hosts are unique cluster-wide, so the first cell to create the Ingress owns the host and the other cell's creation is rejected. This race can leave the baseline without routes for the tenant and break tenant route synchronization.

## Guard behavior

The guard is applied on the active-tenant path that processes tenant state received from tenant-manager (`upsertTenantFromTM`). Site selection is delegated to `activeTenantSites`:

- **Baseline** keeps its existing behavior: it resolves or generates the sites for the tenant, including hosts built from `domainName`. The baseline remains the owner of tenant-domain hosts.
- **Satellite** (composite satellite mode) uses `satelliteSites`:
  1. Reads the tenant already stored in the satellite's site-management database.
  2. If the tenant does not exist yet, keeps an empty `default` site so platform routes can still be returned. Any other database error is returned to the caller; the tenant configuration is not overwritten with empty sites.
  3. Drops every stored address whose host is the tenant `domainName` itself or a subdomain of it (`isHostOfDomain`). The comparison ignores case and port; an empty `domainName` matches nothing.
  4. Drops services that are left without addresses. A site left without services is kept, so `GENERAL` routes can still be merged into it when the tenant is read.
  5. Returns the remaining sites. It does not list public services and does not generate default tenant routes.

The tenant's real `domainName` is still stored on the satellite. The guard does not generate hosts; it only filters the sites the satellite already has. On the next synchronization pass, routes for the dropped hosts are deleted, while routes for the remaining hosts (for example, satellite-local or platform hosts outside the tenant domain) are kept.

## Effect

- Tenant-domain hosts for the baseline domain are created by the baseline only.
- A satellite does not race the baseline for the same host.
- Satellite routes whose hosts are not under the tenant domain are preserved.
- A satellite tenant keeps an empty site (and `GENERAL` routes remain visible in `GET /api/v1/routes/{tenantId}`) even after all of its stored services are removed.
- A database error while reading the stored tenant aborts the synchronization instead of overwriting the existing tenant routes.
- If `domainName` is empty, the guard drops nothing and platform route behavior is unchanged.
- Platform `GENERAL` routes and their Ingresses are managed separately by the platform and are not removed by this guard.

## Limitations and future direction

This is an interim guard, not a per-cell route assignment. In particular:

- A satellite does not get a tenant-domain host from this guard. A service that exists only on a satellite can still be reached through an existing platform/`GENERAL` route, but the guard does not create a new `<prefix>.<domainName>` host for it.
- The guard does not replace explicit route ownership. The intended end state is explicit route assignment per cell, where a satellite creates a tenant host only when that host is assigned to it.

## Code map

| File | Responsibility |
|---|---|
| `site-management-service/synchronizer/satellite_sites.go` | `satelliteSites`, `sitesWithoutBaselineHosts`, `isHostOfDomain` — filtering stored satellite sites by the tenant domain |
| `site-management-service/synchronizer/synchronizer.go` | `upsertTenantFromTM`, `activeTenantSites` — applying the guard on the active-tenant path; `generateRoutesForServices` and `generateShoppingRoute` — route generation for non-empty and empty domains |
| `site-management-service/synchronizer/satellite_sites_test.go` | Pure unit tests for domain matching, case and port handling, look-alike domains, empty domain, immutability of stored sites, empty sites, and `GENERAL` route merging |
| `site-management-service/synchronizer/satellite_sites_error_test.go` | Pure error-handling tests: database errors are returned, tenant-not-found is recognized |
| `site-management-service/synchronizer/satellite_watch_test.go` | Database-backed watch tests: baseline hosts dropped, satellite own routes kept, new active tenant gets no generated routes, empty site keeps `GENERAL` routes, stale baseline route removed, baseline unchanged |

When the guard drops hosts, the satellite logs an informational message with the number of dropped hosts, the domain, and the tenant ID.

## Verification

Run the pure guard tests without a database:

```bash
cd site-management-service
go test ./synchronizer/ -run 'TestSitesWithoutBaselineHosts|TestSatelliteSites_ReturnsDatabaseError|TestActiveTenantSites_BaselineReturnsDatabaseError|TestIsTenantNotFoundError' -count=1
go build ./...
go vet ./synchronizer/
```

The watch tests in `satellite_watch_test.go` use a PostgreSQL test database and are run in CI.
