package recoverylock_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"cosmossdk.io/log"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	"github.com/regen-network/regen-ledger/v7/app"
	"github.com/regen-network/regen-ledger/v7/app/recoverylock"
	"github.com/stretchr/testify/require"
)

func TestRegenRecoveryLockPrefix(t *testing.T) {
	a := newApp(t)
	address, err := a.AccountKeeper.AddressCodec().BytesToString(make([]byte, 20))
	require.NoError(t, err)
	prefix, _, ok := strings.Cut(address, "1")
	require.True(t, ok)
	require.Equal(t, recoverylock.AccountPrefix, prefix)
}

func newApp(t *testing.T, options ...func(*baseapp.BaseApp)) *app.RegenApp {
	t.Helper()
	return app.NewRegenApp(log.NewNopLogger(), dbm.NewMemDB(), nil, true, 0,
		simtestutil.NewAppOptionsWithFlagHome(t.TempDir()), nil, options...)
}

func TestRoutedMessages(t *testing.T) {
	a := newApp(t)
	var routes []string
	for _, msg := range a.InterfaceRegistry().ListImplementations("cosmos.base.v1beta1.Msg") {
		if a.MsgServiceRouter().HandlerByTypeURL(msg) != nil {
			routes = append(routes, msg)
		}
	}
	slices.Sort(routes)
	require.NotEmpty(t, routes)
	expected, err := os.ReadFile("testdata/routed-messages.txt")
	require.NoError(t, err, "registered routes:\n%s", strings.Join(routes, "\n"))
	require.Equal(t, string(expected), strings.Join(routes, "\n")+"\n")
}
