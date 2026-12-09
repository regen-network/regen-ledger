//go:build recoverylock_test

package recoverylock_test

import (
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	"github.com/cosmos/cosmos-sdk/x/group"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/cosmos/gogoproto/proto"
	icahosttypes "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/host/types"
	icatypes "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/types"
	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	channeltypes "github.com/cosmos/ibc-go/v10/modules/core/04-channel/types"
	ibchost "github.com/cosmos/ibc-go/v10/modules/core/24-host"
	ibcexported "github.com/cosmos/ibc-go/v10/modules/core/exported"
	localhost "github.com/cosmos/ibc-go/v10/modules/light-clients/09-localhost"
	marketapi "github.com/regen-network/regen-ledger/api/v2/regen/ecocredit/marketplace/v1"
	"github.com/regen-network/regen-ledger/v7/app"
	"github.com/regen-network/regen-ledger/v7/app/recoverylock"
	"github.com/regen-network/regen-ledger/x/ecocredit/v4"
	markettypes "github.com/regen-network/regen-ledger/x/ecocredit/v4/marketplace/types/v1"
	creditmodule "github.com/regen-network/regen-ledger/x/ecocredit/v4/module"
	"github.com/stretchr/testify/require"
)

func TestSignedMarketplaceSettlement(t *testing.T) {
	sellerKey, buyerKey := testKey("listed-0"), secp256k1.GenPrivKey()
	seller, buyer := testAddr(sellerKey), testAddr(buyerKey)
	a, ctx := signedApp(t, 1, sellerKey, buyerKey)
	balances := seedCredits(t, a, ctx, seller)
	cm, ok := a.ModuleManager.Modules[ecocredit.ModuleName].(*creditmodule.Module)
	require.True(t, ok)
	_, _, market := cm.Keeper.GetStateStores()
	require.NoError(t, market.AllowedDenomTable().Save(ctx, &marketapi.AllowedDenom{BankDenom: "uregen", DisplayDenom: "REGEN", Exponent: 6}))
	price := sdk.NewInt64Coin("uregen", 100)
	sell := &markettypes.MsgSell{Seller: seller.String(), Orders: []*markettypes.MsgSell_Order{
		{BatchDenom: batchDenom, Quantity: "1", AskPrice: &price, DisableAutoRetire: true},
	}}
	result := signedBlock(t, a, 1, sellerKey, sell)
	require.Zero(t, result.Code, result.Log)
	ctx = a.NewUncachedContext(false, cmtproto.Header{})
	sellerBefore := a.BankKeeper.GetBalance(ctx, seller, "uregen")
	buyerBefore := a.BankKeeper.GetBalance(ctx, buyer, "uregen")
	order, err := market.SellOrderTable().Get(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, []byte(seller), order.Seller)
	buy := &markettypes.MsgBuyDirect{Buyer: buyer.String(), Orders: []*markettypes.MsgBuyDirect_Order{
		{SellOrderId: 1, Quantity: "1", BidPrice: &price, DisableAutoRetire: true},
	}}
	result = signedBlock(t, a, 2, buyerKey, buy)
	require.Equal(t, "recoverylock", result.Codespace, result.Log)
	require.Contains(t, result.Log, "listed seller")
	ctx = a.NewUncachedContext(false, cmtproto.Header{})
	order, err = market.SellOrderTable().Get(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, "1", order.Quantity)
	balance, err := balances.BatchBalanceTable().Get(ctx, seller, 1)
	require.NoError(t, err)
	require.Equal(t, "1", balance.EscrowedAmount)
	require.Equal(t, sellerBefore, a.BankKeeper.GetBalance(ctx, seller, "uregen"))
	require.Equal(t, buyerBefore.Sub(coins(750)[0]), a.BankKeeper.GetBalance(ctx, buyer, "uregen"))
}

func TestSignedListedGroupRole(t *testing.T) {
	ownerKey, otherKey, payerKey := testKey("listed-0"), secp256k1.GenPrivKey(), testKey("fee-payer-0")
	owner, other, payer := testAddr(ownerKey), testAddr(otherKey), testAddr(payerKey)
	a, ctx := signedApp(t, 2, ownerKey, otherKey, payerKey)
	policy := group.NewThresholdDecisionPolicy("1", time.Hour, 0)
	create, err := group.NewMsgCreateGroupWithPolicy(owner.String(), []group.MemberRequest{
		{Address: owner.String(), Weight: "1"}, {Address: other.String(), Weight: "1"},
	}, "", "", false, policy)
	require.NoError(t, err)
	setup := ctx.WithBlockHeight(1)
	config, err := a.GroupKeeper.CreateGroupWithPolicy(setup, create)
	require.NoError(t, err)
	policyAddr, err := sdk.AccAddressFromBech32(config.GroupPolicyAddress)
	require.NoError(t, err)
	require.NoError(t, a.BankKeeper.SendCoins(setup, other, policyAddr, coins(5)))
	proposal, err := group.NewMsgSubmitProposal(config.GroupPolicyAddress, []string{other.String()},
		[]sdk.Msg{banktypes.NewMsgSend(policyAddr, other, coins(5))}, "", group.Exec_EXEC_UNSPECIFIED, "Test proposal", "Test summary")
	require.NoError(t, err)
	submitted, err := a.GroupKeeper.SubmitProposal(setup, proposal)
	require.NoError(t, err)
	_, err = a.GroupKeeper.Vote(setup, &group.MsgVote{ProposalId: submitted.ProposalId, Voter: other.String(), Option: group.VOTE_OPTION_YES})
	require.NoError(t, err)
	ownerBefore := a.BankKeeper.GetBalance(ctx, owner, "uregen")
	payerBefore := a.BankKeeper.GetBalance(ctx, payer, "uregen")
	prohibited := signedTx(t, a, ctx, []sdk.Msg{&group.MsgExec{ProposalId: submitted.ProposalId, Executor: owner.String()}}, payer, nil, ownerKey, payerKey)
	allowed := signedTx(t, a, ctx, []sdk.Msg{&group.MsgExec{ProposalId: submitted.ProposalId, Executor: other.String()}}, nil, nil, otherKey)
	result, err := a.FinalizeBlock(&abci.RequestFinalizeBlock{Height: 2, Time: ctx.BlockTime(), Txs: [][]byte{prohibited, allowed}})
	require.NoError(t, err)
	require.Len(t, result.TxResults, 2)
	require.Equal(t, "recoverylock", result.TxResults[0].Codespace, result.TxResults[0].Log)
	require.Zero(t, result.TxResults[1].Code, result.TxResults[1].Log)
	ctx = a.NewContext(false)
	require.True(t, a.BankKeeper.GetBalance(ctx, policyAddr, "uregen").IsZero())
	require.Equal(t, ownerBefore, a.BankKeeper.GetBalance(ctx, owner, "uregen"))
	require.Equal(t, payerBefore, a.BankKeeper.GetBalance(ctx, payer, "uregen"))
}

func TestSignedICAHostDispatch(t *testing.T) {
	ownerKey, otherKey := testKey("listed-0"), secp256k1.GenPrivKey()
	owner, other := testAddr(ownerKey), testAddr(otherKey)
	a, ctx := signedApp(t, 2, ownerKey, otherKey)
	ctx = ctx.WithBlockHeight(2)
	const connection = ibcexported.LocalhostConnectionID
	const channel = "channel-0"
	send := banktypes.NewMsgSend(owner, other, coins(1))
	a.ICAHostKeeper.SetParams(ctx, icahosttypes.NewParams(true, []string{sdk.MsgTypeURL(send)}))
	port, err := icatypes.NewControllerPortID(owner.String())
	require.NoError(t, err)
	metadata := icatypes.NewMetadata(icatypes.Version, connection, connection, owner.String(), icatypes.EncodingProtobuf, icatypes.TxTypeSDKMultiMsg)
	a.IBCKeeper.ChannelKeeper.SetChannel(ctx, icatypes.HostPortID, channel,
		channeltypes.NewChannel(channeltypes.OPEN, channeltypes.ORDERED, channeltypes.NewCounterparty(port, channel), []string{connection}, string(icatypes.ModuleCdc.MustMarshalJSON(&metadata))))
	a.ICAHostKeeper.SetInterchainAccountAddress(ctx, connection, port, owner.String())
	data, err := icatypes.SerializeCosmosTx(a.AppCodec(), []proto.Message{send}, icatypes.EncodingProtobuf)
	require.NoError(t, err)
	packet := channeltypes.Packet{Sequence: 1, SourcePort: port, SourceChannel: channel, DestinationPort: icatypes.HostPortID, DestinationChannel: channel, TimeoutHeight: clienttypes.NewHeight(0, 10),
		Data: (icatypes.InterchainAccountPacketData{Type: icatypes.EXECUTE_TX, Data: data}).GetBytes()}
	ownerBefore := a.BankKeeper.GetBalance(ctx, owner, "uregen")
	otherBefore := a.BankKeeper.GetBalance(ctx, other, "uregen")
	_, err = a.ICAHostKeeper.OnRecvPacket(ctx, packet)
	require.ErrorIs(t, err, recoverylock.ErrLocked)
	a.IBCKeeper.ChannelKeeper.SetNextSequenceRecv(ctx, packet.DestinationPort, packet.DestinationChannel, packet.Sequence)
	ctx.KVStore(a.GetKey(ibcexported.StoreKey)).Set(
		ibchost.PacketCommitmentKey(packet.SourcePort, packet.SourceChannel, packet.Sequence),
		channeltypes.CommitPacket(packet),
	)
	recv := channeltypes.NewMsgRecvPacket(packet, localhost.SentinelProof, clienttypes.NewHeight(0, 1), other.String())
	result := signedBlock(t, a, 2, otherKey, recv)
	require.Zero(t, result.Code, result.Log)
	ctx = a.NewUncachedContext(false, cmtproto.Header{})
	ack, found := a.IBCKeeper.ChannelKeeper.GetPacketAcknowledgement(ctx, packet.DestinationPort, packet.DestinationChannel, packet.Sequence)
	require.True(t, found)
	require.Equal(t, channeltypes.CommitAcknowledgement(channeltypes.NewErrorAcknowledgement(recoverylock.ErrLocked).Acknowledgement()), ack)
	require.Equal(t, ownerBefore, a.BankKeeper.GetBalance(ctx, owner, "uregen"))
	require.Equal(t, otherBefore.Sub(coins(750)[0]), a.BankKeeper.GetBalance(ctx, other, "uregen"))
}

func recoveryBlock(t *testing.T, a *app.RegenApp, height int64, payerKey, ownerKey cryptotypes.PrivKey, msg sdk.Msg) *abci.ExecTxResult {
	t.Helper()
	return finalizeSigned(t, a, height, testAddr(payerKey), msg, ownerKey, payerKey)
}

func TestSignedStakingPayouts(t *testing.T) {
	ownerKey, payerKey, otherKey, recoveryKey := testKey("listed-0"), testKey("fee-payer-0"), secp256k1.GenPrivKey(), testKey("recovery")
	owner, other, recovery := testAddr(ownerKey), testAddr(otherKey), testAddr(recoveryKey)
	a, ctx := signedApp(t, 1, ownerKey, payerKey, otherKey, recoveryKey)
	validators, err := a.StakingKeeper.GetAllValidators(ctx)
	require.NoError(t, err)
	require.Len(t, validators, 1)
	val := validators[0]
	valAddr, err := sdk.ValAddressFromBech32(val.OperatorAddress)
	require.NoError(t, err)
	staking, err := a.StakingKeeper.GetParams(ctx)
	require.NoError(t, err)
	staking.UnbondingTime = 3 * time.Second
	require.NoError(t, a.StakingKeeper.SetParams(ctx, staking))
	stake := sdk.NewInt64Coin(staking.BondDenom, 300000)
	result := signedBlock(t, a, 1, ownerKey, stakingtypes.NewMsgDelegate(owner.String(), val.OperatorAddress, stake))
	require.Zero(t, result.Code, result.Log)
	ctx = a.NewUncachedContext(false, cmtproto.Header{}).WithBlockHeight(2).WithBlockTime(time.Unix(102, 0).UTC())
	require.NoError(t, a.DistrKeeper.SetWithdrawAddr(ctx, owner, other))
	allocate := func(ctx sdk.Context) {
		t.Helper()
		require.NoError(t, a.BankKeeper.SendCoinsFromAccountToModule(ctx, other, distrtypes.ModuleName, coins(20000)))
		current, err := a.StakingKeeper.GetValidator(ctx, valAddr)
		require.NoError(t, err)
		require.NoError(t, a.DistrKeeper.AllocateTokensToValidator(ctx, current, sdk.NewDecCoinsFromCoins(coins(20000)...)))
	}
	allocate(ctx)
	withdraw := &distrtypes.MsgWithdrawDelegatorReward{DelegatorAddress: owner.String(), ValidatorAddress: val.OperatorAddress}
	result = recoveryBlock(t, a, 2, payerKey, ownerKey, withdraw)
	require.Equal(t, "recoverylock", result.Codespace, result.Log)

	ctx = a.NewUncachedContext(false, cmtproto.Header{}).WithBlockHeight(3).WithBlockTime(time.Unix(103, 0).UTC())
	ownerBefore := a.BankKeeper.GetBalance(ctx, owner, "uregen")
	otherBefore := a.BankKeeper.GetBalance(ctx, other, "uregen")
	shares, err := a.StakingKeeper.ValidateUnbondAmount(ctx, owner, valAddr, stake.Amount.QuoRaw(3))
	require.NoError(t, err)
	_, _, err = a.StakingKeeper.Undelegate(ctx, owner, valAddr, shares)
	require.NoError(t, err)
	destination, err := a.DistrKeeper.GetDelegatorWithdrawAddr(ctx, owner)
	require.NoError(t, err)
	require.Equal(t, owner, destination)
	require.True(t, a.BankKeeper.GetBalance(ctx, owner, "uregen").IsGT(ownerBefore))
	require.Equal(t, otherBefore, a.BankKeeper.GetBalance(ctx, other, "uregen"))
	result = recoveryBlock(t, a, 3, payerKey, ownerKey, &distrtypes.MsgSetWithdrawAddress{DelegatorAddress: owner.String(), WithdrawAddress: recovery.String()})
	require.Zero(t, result.Code, result.Log)
	ctx = a.NewUncachedContext(false, cmtproto.Header{})
	allocate(ctx)
	recoveryBefore := a.BankKeeper.GetBalance(ctx, recovery, "uregen")
	result = recoveryBlock(t, a, 4, payerKey, ownerKey, withdraw)
	require.Zero(t, result.Code, result.Log)
	ctx = a.NewUncachedContext(false, cmtproto.Header{})
	require.True(t, a.BankKeeper.GetBalance(ctx, recovery, "uregen").IsGT(recoveryBefore))
	allocate(ctx)
	recoveryBefore = a.BankKeeper.GetBalance(ctx, recovery, "uregen")
	undelegate := stakingtypes.NewMsgUndelegate(owner.String(), val.OperatorAddress, sdk.NewInt64Coin(staking.BondDenom, 100000))
	result = recoveryBlock(t, a, 5, payerKey, ownerKey, undelegate)
	require.Zero(t, result.Code, result.Log)
	ctx = a.NewUncachedContext(false, cmtproto.Header{})
	require.True(t, a.BankKeeper.GetBalance(ctx, recovery, "uregen").IsGT(recoveryBefore))
	ownerBefore = a.BankKeeper.GetBalance(ctx, owner, staking.BondDenom)
	_, err = a.FinalizeBlock(&abci.RequestFinalizeBlock{Height: 6, Time: time.Unix(108, 0).UTC()})
	require.NoError(t, err)
	require.Equal(t, ownerBefore.Add(sdk.NewInt64Coin(staking.BondDenom, 200000)), a.BankKeeper.GetBalance(a.NewContext(false), owner, staking.BondDenom))
}
