//go:build !recoverylock_test

package recoverylock

import (
	"cosmossdk.io/core/address"
	"cosmossdk.io/log"
	"github.com/regen-network/regen-ledger/v7/app/recoverylock/core"
)

func testConfig(string, address.Codec, map[string]bool, log.Logger) (*core.Config, error) {
	return nil, nil
}
