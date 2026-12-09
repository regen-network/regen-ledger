//go:build recoverylock_release

package recoverylock_test

import (
	"testing"

	"github.com/regen-network/regen-ledger/v7/app/recoverylock"
	"github.com/stretchr/testify/require"
)

func TestEmbeddedReleaseManifest(t *testing.T) {
	a := newApp(t)
	cfg, err := recoverylock.Config("regen-1", a.AccountKeeper.AddressCodec(), a.BlockAddresses(), nil)
	require.NoError(t, err)
	require.NotNil(t, cfg)
}
