package lib

import (
	"testing"

	"github.com/netcracker/qubership-core-lib-go/v3/configloader"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetPaasMediationUrl_DefaultsToPaasMediationService(t *testing.T) {
	t.Setenv("PAAS_MEDIATION_ADDRESS", "")
	configloader.Init(configloader.EnvPropertySource())

	u, err := getPaasMediationUrl()

	require.NoError(t, err)
	assert.Equal(t, "http://paas-mediation:8080", u.String())
}

func TestGetPaasMediationUrl_UsesPaasMediationAddress(t *testing.T) {
	t.Setenv("PAAS_MEDIATION_ADDRESS", "https://paas-mediation:8443")
	configloader.Init(configloader.EnvPropertySource())

	u, err := getPaasMediationUrl()

	require.NoError(t, err)
	assert.Equal(t, "https://paas-mediation:8443", u.String())
}

func TestGetPaasMediationUrl_RejectsInvalidAddress(t *testing.T) {
	t.Setenv("PAAS_MEDIATION_ADDRESS", "http://paas mediation:8080")
	configloader.Init(configloader.EnvPropertySource())

	_, err := getPaasMediationUrl()

	assert.Error(t, err)
}

func TestGetPaasMediationUrl_RejectsAddressWithoutSchemeOrHost(t *testing.T) {
	t.Setenv("PAAS_MEDIATION_ADDRESS", "paas-mediation:8080")
	configloader.Init(configloader.EnvPropertySource())

	_, err := getPaasMediationUrl()

	assert.Error(t, err)
}
