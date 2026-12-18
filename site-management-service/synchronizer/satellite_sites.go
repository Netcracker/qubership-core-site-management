package synchronizer

import (
	"context"
	"errors"
	"net"
	"strings"

	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/domain"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/exceptions"
	"github.com/netcracker/qubership-core-site-management/site-management-service/v2/tm"
)

// satelliteSites returns the sites a composite satellite stores for an active tenant that it learned from a
// tenant-manager watch event.
//
// The event carries the domain of the baseline. A satellite must not turn that domain into tenant hosts: the baseline
// builds the same hosts, the cluster accepts a host once, and whichever cell creates it first owns it. So the satellite
// keeps the routes it already stores, without the hosts of the baseline domain, and generates no default routes.
//
// This is the interim guard of the composite route ownership design. It is replaced by explicit route assignment per
// cell, where a satellite creates a tenant host only when it is assigned one.
func (s *Synchronizer) satelliteSites(ctx context.Context, tenant tm.Tenant) (domain.Sites, error) {
	stored, err := s.dao.FindByTenantId(ctx, tenant.ObjectId)
	if err != nil {
		if isTenantNotFoundError(err) {
			logger.InfoC(ctx, "Tenant %s has no routes stored on this satellite yet: %v", tenant.ObjectId, err)
			return domain.Sites{defaultNamespace: domain.Services{}}, nil
		}
		logger.ErrorC(ctx, "Failed to find routes stored on this satellite for tenant %s: %v", tenant.ObjectId, err)
		return nil, err
	}

	sites, dropped := sitesWithoutBaselineHosts(stored, tenant.DomainName)
	if len(sites) == 0 {
		sites[defaultNamespace] = domain.Services{}
	}
	if dropped > 0 {
		logger.InfoC(ctx, "Satellite drops %d host(s) of the baseline domain %s from the routes of tenant %s: "+
			"tenant hosts of the baseline domain are created by the baseline only", dropped, tenant.DomainName, tenant.ObjectId)
	}
	return sites, nil
}

// isTenantNotFoundError reports whether err means that the tenant has no row yet, as opposed to a database failure.
func isTenantNotFoundError(err error) bool {
	var tenantNotFound exceptions.TenantNotFoundError
	return errors.As(err, &tenantNotFound)
}

// sitesWithoutBaselineHosts returns a copy of the stored sites without the addresses that belong to the baseline
// domain, and the number of addresses it dropped. A service left without addresses is removed. A site left without
// services is kept so GENERAL routes can still be merged into it. The stored value is not changed. A nil stored
// tenant gives empty sites.
func sitesWithoutBaselineHosts(stored *domain.TenantDns, baselineDomain string) (domain.Sites, int) {
	if stored == nil {
		return domain.Sites{}, 0
	}

	sites := domain.Sites{}
	dropped := 0
	for siteName, services := range stored.Sites {
		kept, siteDropped := servicesWithoutBaselineHosts(services, baselineDomain)
		sites[siteName] = kept
		dropped += siteDropped
	}
	return sites, dropped
}

// servicesWithoutBaselineHosts filters the addresses of every service and drops the services that are left empty.
func servicesWithoutBaselineHosts(services domain.Services, baselineDomain string) (domain.Services, int) {
	kept := domain.Services{}
	dropped := 0
	for serviceName, addresses := range services {
		keptAddresses := addressesWithoutBaselineHosts(addresses, baselineDomain)
		if len(keptAddresses) > 0 {
			kept[serviceName] = keptAddresses
		}
		dropped += len(addresses) - len(keptAddresses)
	}
	return kept, dropped
}

// addressesWithoutBaselineHosts returns the addresses whose host does not belong to the baseline domain.
func addressesWithoutBaselineHosts(addresses domain.AddressList, baselineDomain string) domain.AddressList {
	kept := make(domain.AddressList, 0, len(addresses))
	for _, address := range addresses {
		if !isHostOfDomain(address, baselineDomain) {
			kept = append(kept, address)
		}
	}
	return kept
}

// isHostOfDomain reports whether the host of the address is the domain or a host below it. The comparison ignores
// case and port. An empty domain matches nothing.
func isHostOfDomain(address domain.Address, baselineDomain string) bool {
	suffix := strings.ToLower(strings.Trim(baselineDomain, ". "))
	if suffix == "" {
		return false
	}
	host := hostWithoutPort(strings.ToLower(address.Host()))
	return host == suffix || strings.HasSuffix(host, "."+suffix)
}

// hostWithoutPort returns the host without its port, or the host unchanged when it has no port.
func hostWithoutPort(host string) string {
	withoutPort, _, err := net.SplitHostPort(host)
	if err != nil {
		return host
	}
	return withoutPort
}
