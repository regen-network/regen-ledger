//go:build recoverylock_test

package recoverylock

import (
	_ "embed"

	"cosmossdk.io/core/address"
	"cosmossdk.io/log"
	"github.com/regen-network/regen-ledger/v7/app/recoverylock/core"
)

//go:embed testdata/listed.txt
var testListed []byte

//go:embed testdata/params.json
var testParams []byte

func testConfig(_ string, ac address.Codec, blocked map[string]bool, logger log.Logger) (*core.Config, error) {
	return loadManifest(testListed, testParams, ac, blocked, true, logger)
}
