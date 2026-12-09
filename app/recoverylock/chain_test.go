//go:build recoverylock_test

package recoverylock

import (
	"testing"

	authcodec "github.com/cosmos/cosmos-sdk/codec/address"
	"github.com/stretchr/testify/require"
)

func TestTaggedManifest(t *testing.T) {
	ac := authcodec.NewBech32Codec(AccountPrefix)
	cfg, err := Config("regen-recoverylock-test", ac, nil, nil)
	require.NoError(t, err)
	require.True(t, cfg.Active(2, 101))
	_, err = loadManifest(testListed, testParams, ac, nil, false, nil)
	require.Error(t, err)
}
