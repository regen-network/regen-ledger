package recoverylock

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	authcodec "github.com/cosmos/cosmos-sdk/codec/address"
	sdk "github.com/cosmos/cosmos-sdk/types"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	distribution "github.com/cosmos/cosmos-sdk/x/distribution/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/regen-network/regen-ledger/v7/app/recoverylock/core"
	credits "github.com/regen-network/regen-ledger/x/ecocredit/v4/base/types/v1"
	basket "github.com/regen-network/regen-ledger/x/ecocredit/v4/basket/types/v1"
	market "github.com/regen-network/regen-ledger/x/ecocredit/v4/marketplace/types/v1"
	"github.com/stretchr/testify/require"
)

type withdrawAddress struct{ address sdk.AccAddress }

func (w *withdrawAddress) GetDelegatorWithdrawAddr(context.Context, sdk.AccAddress) (sdk.AccAddress, error) {
	return w.address, nil
}

type sellOrderOwner struct{ address string }

func (r *sellOrderOwner) SellOrder(context.Context, *market.QuerySellOrderRequest) (*market.QuerySellOrderResponse, error) {
	return &market.QuerySellOrderResponse{SellOrder: &market.SellOrderInfo{Seller: r.address}}, nil
}

func TestRecoveryRules(t *testing.T) {
	ac := authcodec.NewBech32Codec(AccountPrefix)
	owner, err := ac.StringToBytes(knownTestAccounts[0])
	require.NoError(t, err)
	other, err := ac.StringToBytes(knownTestAccounts[1])
	require.NoError(t, err)
	recovery, err := ac.StringToBytes(recoveryAddress)
	require.NoError(t, err)
	payer, err := ac.StringToBytes(feePayers[0])
	require.NoError(t, err)
	cfg, err := core.NewConfig([][]byte{owner}, recovery, [][]byte{payer}, 2, 1000)
	require.NoError(t, err)
	withdraw := &withdrawAddress{address: owner}
	lock := New(cfg, nil, ac, withdraw, nil)
	ctx := sdk.Context{}.WithContext(context.Background()).WithBlockHeight(2).WithBlockTime(time.Unix(102, 0).UTC())
	src, err := ac.BytesToString(owner)
	require.NoError(t, err)
	outside, err := ac.BytesToString(other)
	require.NoError(t, err)
	for _, tc := range []struct {
		name string
		msg  sdk.Msg
		ok   bool
	}{
		{"send to recovery", &bank.MsgSend{FromAddress: src, ToAddress: recoveryAddress}, true},
		{"send elsewhere", &bank.MsgSend{FromAddress: src, ToAddress: outside}, false},
		{"basket take", &basket.MsgTake{Owner: src}, false},
		{"basket put", &basket.MsgPut{Owner: src}, false},
		{"tradable credits", &credits.MsgSend{Sender: src, Recipient: recoveryAddress, Credits: []*credits.MsgSend_SendCredits{{TradableAmount: "1", RetiredAmount: "0.000"}}}, true},
		{"retire credits", &credits.MsgSend{Sender: src, Recipient: recoveryAddress, Credits: []*credits.MsgSend_SendCredits{{RetiredAmount: "1"}}}, false},
		{"undelegate", &staking.MsgUndelegate{DelegatorAddress: src}, true},
		{"cancel unbonding", &staking.MsgCancelUnbondingDelegation{DelegatorAddress: src}, true},
		{"redelegate", &staking.MsgBeginRedelegate{DelegatorAddress: src}, false},
		{"withdraw rewards", &distribution.MsgWithdrawDelegatorReward{DelegatorAddress: src}, true},
		{"set own withdraw", &distribution.MsgSetWithdrawAddress{DelegatorAddress: src, WithdrawAddress: src}, true},
		{"set recovery withdraw", &distribution.MsgSetWithdrawAddress{DelegatorAddress: src, WithdrawAddress: recoveryAddress}, true},
		{"set other withdraw", &distribution.MsgSetWithdrawAddress{DelegatorAddress: src, WithdrawAddress: outside}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := lock.checkRule(ctx, tc.msg, owner)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrLocked)
			}
		})
	}

	_, err = lock.SendRestriction()(ctx, owner, other, nil)
	require.ErrorIs(t, err, ErrLocked)
	_, err = lock.SendRestriction()(ctx, owner, recovery, nil)
	require.ErrorIs(t, err, ErrLocked)
	_, err = lock.SendRestriction()(ctx.WithValue(bankRecoveryKey{}, true), owner, recovery, nil)
	require.NoError(t, err)
	_, err = lock.SendRestriction()(ctx, other, owner, nil)
	require.NoError(t, err)
	require.ErrorIs(t, (StakingBank{L: lock}).DelegateCoinsFromAccountToModule(ctx, owner, "bonded", nil), ErrLocked)
	fees := FeeGrants{L: lock}
	require.ErrorIs(t, fees.UseGrantedFees(ctx, owner, other, nil, nil), ErrLocked)
	require.ErrorIs(t, fees.UseGrantedFees(ctx, other, owner, nil, nil), ErrLocked)

	undelegate := &staking.MsgUndelegate{DelegatorAddress: src}
	require.NoError(t, lock.checkRule(ctx, undelegate, owner))
	withdraw.address = other
	require.ErrorIs(t, lock.checkRule(ctx, undelegate, owner), ErrLocked)

	marketReader := &sellOrderOwner{address: outside}
	lock.SetSellOrderReader(marketReader)
	buy := &market.MsgBuyDirect{Orders: []*market.MsgBuyDirect_Order{{SellOrderId: 1}}}
	require.NoError(t, lock.checkSellOrders(ctx, buy))
	marketReader.address = src
	require.ErrorIs(t, lock.checkExecution(ctx, buy), ErrLocked)
}

func TestListedSignerPolicyInventory(t *testing.T) {
	contents, err := os.ReadFile("testdata/routed-messages.txt")
	require.NoError(t, err)
	lock := New(nil, nil, nil, nil, nil)
	allowed := []string{
		"/cosmos.authz.v1beta1.MsgRevoke",
		"/cosmos.bank.v1beta1.MsgMultiSend",
		"/cosmos.bank.v1beta1.MsgSend",
		"/cosmos.distribution.v1beta1.MsgSetWithdrawAddress",
		"/cosmos.distribution.v1beta1.MsgWithdrawDelegatorReward",
		"/cosmos.staking.v1beta1.MsgCancelUnbondingDelegation",
		"/cosmos.staking.v1beta1.MsgUndelegate",
		"/regen.ecocredit.v1.MsgSend",
	}
	require.Equal(t, allowed, lock.Rules.Types())
	for _, route := range strings.Fields(string(contents)) {
		if !slices.Contains(allowed, route) {
			require.Error(t, lock.Rules.Check(nil, nil, route, nil, nil), route)
		}
	}
}
