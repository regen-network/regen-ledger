//go:build !recoverylock_test

package recoverylock

import (
	"testing"

	authcodec "github.com/cosmos/cosmos-sdk/codec/address"
	"github.com/stretchr/testify/require"
)

func TestNonMainnetDefaultInactive(t *testing.T) {
	cfg, err := Config("regen-unrelated", authcodec.NewBech32Codec(AccountPrefix), nil, nil)
	require.NoError(t, err)
	require.Nil(t, cfg)
}
