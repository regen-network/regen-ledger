//go:build recoverylock_test

package recoverylock_test

import (
	"crypto/sha256"
	"encoding/json"
	"testing"
	"time"

	"cosmossdk.io/math"
	"cosmossdk.io/x/feegrant"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/crypto/ed25519"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	clienttx "github.com/cosmos/cosmos-sdk/client/tx"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	"github.com/cosmos/cosmos-sdk/x/group"
	creditapi "github.com/regen-network/regen-ledger/api/v2/regen/ecocredit/v1"
	"github.com/regen-network/regen-ledger/v7/app"
	"github.com/regen-network/regen-ledger/x/ecocredit/v4"
	credittypes "github.com/regen-network/regen-ledger/x/ecocredit/v4/base/types/v1"
	creditmodule "github.com/regen-network/regen-ledger/x/ecocredit/v4/module"
	"github.com/stretchr/testify/require"
)

const testChain = "regen-recoverylock-test"

func testKey(role string) cryptotypes.PrivKey {
	seed := sha256.Sum256([]byte("regen-recoverylock-test-" + role))
	return &secp256k1.PrivKey{Key: seed[:]}
}

func testAddr(key cryptotypes.PrivKey) sdk.AccAddress {
	return sdk.AccAddress(key.PubKey().Address())
}

func coins(n int64) sdk.Coins { return sdk.NewCoins(sdk.NewInt64Coin("uregen", n)) }

func signedTx(t *testing.T, app *app.RegenApp, ctx sdk.Context, msgs []sdk.Msg,
	payer, granter sdk.AccAddress, keys ...cryptotypes.PrivKey) []byte {
	t.Helper()
	return signedTxWithFee(t, app, ctx, msgs, coins(750), payer, granter, keys...)
}

func signedTxWithFee(t *testing.T, app *app.RegenApp, ctx sdk.Context, msgs []sdk.Msg,
	fee sdk.Coins, payer, granter sdk.AccAddress, keys ...cryptotypes.PrivKey) []byte {
	t.Helper()
	cfg := app.TxConfig()
	builder := cfg.NewTxBuilder()
	require.NoError(t, builder.SetMsgs(msgs...))
	builder.SetGasLimit(300000)
	builder.SetFeeAmount(fee)
	if payer != nil {
		builder.SetFeePayer(payer)
	}
	if granter != nil {
		builder.SetFeeGranter(granter)
	}

	mode := signing.SignMode(cfg.SignModeHandler().DefaultMode())
	sigs := make([]signing.SignatureV2, len(keys))
	for i, key := range keys {
		account := app.AccountKeeper.GetAccount(ctx, testAddr(key))
		require.NotNil(t, account)
		sigs[i] = signing.SignatureV2{
			PubKey: key.PubKey(), Sequence: account.GetSequence(),
			Data: &signing.SingleSignatureData{SignMode: mode},
		}
	}
	require.NoError(t, builder.SetSignatures(sigs...))
	for i, key := range keys {
		account := app.AccountKeeper.GetAccount(ctx, testAddr(key))
		sig, err := clienttx.SignWithPrivKey(ctx, mode, authsigning.SignerData{
			ChainID: testChain, AccountNumber: account.GetAccountNumber(), Sequence: account.GetSequence(),
		}, builder, key, cfg, account.GetSequence())
		require.NoError(t, err)
		sigs[i] = sig
	}
	require.NoError(t, builder.SetSignatures(sigs...))
	raw, err := cfg.TxEncoder()(builder.GetTx())
	require.NoError(t, err)
	return raw
}

func signedApp(t *testing.T, height int64, keys ...cryptotypes.PrivKey) (*app.RegenApp, sdk.Context) {
	t.Helper()
	a := newApp(t, baseapp.SetChainID(testChain))
	state := app.NewDefaultGenesisState(a.AppCodec())
	var accounts []authtypes.GenesisAccount
	var balances []banktypes.Balance
	for _, key := range keys {
		addr := testAddr(key)
		accounts = append(accounts, authtypes.NewBaseAccount(addr, key.PubKey(), 0, 0))
		funding := coins(500000)
		if sdk.DefaultBondDenom != "uregen" {
			funding = funding.Add(sdk.NewInt64Coin(sdk.DefaultBondDenom, 500000))
		}
		balances = append(balances, banktypes.Balance{Address: addr.String(), Coins: funding})
	}
	val := cmttypes.NewValidator(ed25519.GenPrivKey().PubKey(), 1)
	state, err := simtestutil.GenesisStateWithValSet(a.AppCodec(), state,
		cmttypes.NewValidatorSet([]*cmttypes.Validator{val}), accounts, balances...)
	require.NoError(t, err)
	raw, err := json.Marshal(state)
	require.NoError(t, err)
	blockTime := time.Unix(100+height, 0).UTC()
	_, err = a.InitChain(&abci.RequestInitChain{ChainId: testChain, AppStateBytes: raw, InitialHeight: height, Time: blockTime})
	require.NoError(t, err)
	ctx := a.NewContext(false).WithBlockTime(blockTime)
	return a, ctx
}

func finalizeSigned(t *testing.T, a *app.RegenApp, height int64, payer sdk.AccAddress, msg sdk.Msg, keys ...cryptotypes.PrivKey) *abci.ExecTxResult {
	t.Helper()
	ctx := a.NewUncachedContext(false, cmtproto.Header{})
	if a.LastBlockHeight() == 0 {
		ctx = a.NewContext(false)
	}
	raw := signedTx(t, a, ctx, []sdk.Msg{msg}, payer, nil, keys...)
	result, err := a.FinalizeBlock(&abci.RequestFinalizeBlock{Height: height, Time: time.Unix(100+height, 0).UTC(), Txs: [][]byte{raw}})
	require.NoError(t, err)
	require.Len(t, result.TxResults, 1)
	_, err = a.Commit()
	require.NoError(t, err)
	return result.TxResults[0]
}

func signedBlock(t *testing.T, a *app.RegenApp, height int64, key cryptotypes.PrivKey, msg sdk.Msg) *abci.ExecTxResult {
	t.Helper()
	return finalizeSigned(t, a, height, nil, msg, key)
}

const batchDenom = "C01-001-20200101-20201231-001"

func seedCredits(t *testing.T, a *app.RegenApp, ctx sdk.Context, owner sdk.AccAddress) creditapi.StateStore {
	t.Helper()
	cm, ok := a.ModuleManager.Modules[ecocredit.ModuleName].(*creditmodule.Module)
	require.True(t, ok)
	store, _, _ := cm.Keeper.GetStateStores()
	require.NoError(t, store.ClassTable().Insert(ctx, &creditapi.Class{Id: "C01", Admin: owner, CreditTypeAbbrev: "C"}))
	require.NoError(t, store.ProjectTable().Insert(ctx, &creditapi.Project{Id: "C01-001", ClassKey: 1, Admin: owner}))
	require.NoError(t, store.BatchTable().Insert(ctx, &creditapi.Batch{ProjectKey: 1, Issuer: owner, Denom: batchDenom}))
	require.NoError(t, store.BatchBalanceTable().Insert(ctx, &creditapi.BatchBalance{
		BatchKey: 1, Address: owner, TradableAmount: "2.000000", RetiredAmount: "0", EscrowedAmount: "0",
	}))
	require.NoError(t, store.BatchSupplyTable().Insert(ctx, &creditapi.BatchSupply{BatchKey: 1, TradableAmount: "2.000000", RetiredAmount: "0"}))
	return store
}

func storedGroupExecution(t *testing.T, a *app.RegenApp, ctx sdk.Context, owner, other sdk.AccAddress, msg sdk.Msg) *group.MsgExec {
	t.Helper()
	ctx = ctx.WithBlockHeight(1)
	policy := group.NewThresholdDecisionPolicy("1", time.Hour, 0)
	create, err := group.NewMsgCreateGroupWithPolicy(other.String(),
		[]group.MemberRequest{{Address: other.String(), Weight: "1"}}, "", "", false, policy)
	require.NoError(t, err)
	config, err := a.GroupKeeper.CreateGroupWithPolicy(ctx, create)
	require.NoError(t, err)
	policyAddr, err := sdk.AccAddressFromBech32(config.GroupPolicyAddress)
	require.NoError(t, err)
	require.NoError(t, a.AuthzKeeper.SaveGrant(ctx, policyAddr, owner, authz.NewGenericAuthorization(sdk.MsgTypeURL(msg)), nil))
	exec := authz.NewMsgExec(policyAddr, []sdk.Msg{msg})
	propose, err := group.NewMsgSubmitProposal(config.GroupPolicyAddress, []string{other.String()},
		[]sdk.Msg{&exec}, "", group.Exec_EXEC_UNSPECIFIED, "Test proposal", "Test summary")
	require.NoError(t, err)
	proposal, err := a.GroupKeeper.SubmitProposal(ctx, propose)
	require.NoError(t, err)
	_, err = a.GroupKeeper.Vote(ctx, &group.MsgVote{ProposalId: proposal.ProposalId, Voter: other.String(), Option: group.VOTE_OPTION_YES})
	require.NoError(t, err)
	return &group.MsgExec{ProposalId: proposal.ProposalId, Executor: other.String()}
}

func TestRecoveryFinalization(t *testing.T) {
	ownerKey := testKey("listed-0")
	payerKey := testKey("fee-payer-0")
	recoveryKey := testKey("recovery")
	otherKey := secp256k1.GenPrivKey()
	owner, payer, recovery, other := testAddr(ownerKey), testAddr(payerKey), testAddr(recoveryKey), testAddr(otherKey)
	send := banktypes.NewMsgSend(owner, recovery, coins(1))
	exec := authz.NewMsgExec(other, []sdk.Msg{send})
	grant, err := feegrant.NewMsgGrantAllowance(&feegrant.BasicAllowance{SpendLimit: coins(2000)}, other, owner)
	require.NoError(t, err)
	proposal, err := group.NewMsgSubmitProposal(other.String(), []string{other.String()}, []sdk.Msg{send}, "", group.Exec_EXEC_UNSPECIFIED, "Test proposal", "Test summary")
	require.NoError(t, err)
	reset := &distrtypes.MsgSetWithdrawAddress{DelegatorAddress: owner.String(), WithdrawAddress: recovery.String()}
	credit := &credittypes.MsgSend{
		Sender: owner.String(), Recipient: other.String(), Credits: []*credittypes.MsgSend_SendCredits{
			{BatchDenom: batchDenom, TradableAmount: "1"},
		},
	}
	creditRecovery := &credittypes.MsgSend{
		Sender: owner.String(), Recipient: recovery.String(),
		Credits: []*credittypes.MsgSend_SendCredits{{BatchDenom: batchDenom, TradableAmount: "1"}},
	}
	for _, tc := range []struct {
		name      string
		messages  []sdk.Msg
		payer     sdk.AccAddress
		granter   sdk.AccAddress
		keys      []cryptotypes.PrivKey
		rejected  bool
		ownerDiff int64
	}{
		{"recovery bank send", []sdk.Msg{send}, payer, nil, []cryptotypes.PrivKey{ownerKey, payerKey}, false, 1},
		{"recovery bank multisend", []sdk.Msg{banktypes.NewMsgMultiSend(banktypes.NewInput(owner, coins(2)), []banktypes.Output{banktypes.NewOutput(recovery, coins(1)), banktypes.NewOutput(recovery, coins(1))})}, payer, nil, []cryptotypes.PrivKey{ownerKey, payerKey}, false, 2},
		{"wrong multisend destination", []sdk.Msg{banktypes.NewMsgMultiSend(banktypes.NewInput(owner, coins(2)), []banktypes.Output{banktypes.NewOutput(recovery, coins(1)), banktypes.NewOutput(other, coins(1))})}, payer, nil, []cryptotypes.PrivKey{ownerKey, payerKey}, true, 0},
		{"unlisted bank send", []sdk.Msg{banktypes.NewMsgSend(other, owner, coins(1))}, nil, nil, []cryptotypes.PrivKey{otherKey}, false, -1},
		{"self paid", []sdk.Msg{send}, nil, nil, []cryptotypes.PrivKey{ownerKey}, true, 0},
		{"wrong payer", []sdk.Msg{send}, other, nil, []cryptotypes.PrivKey{ownerKey, otherKey}, true, 0},
		{"wrong bank destination", []sdk.Msg{banktypes.NewMsgSend(owner, other, coins(1))}, payer, nil, []cryptotypes.PrivKey{ownerKey, payerKey}, true, 0},
		{"recovery credit send", []sdk.Msg{creditRecovery}, payer, nil, []cryptotypes.PrivKey{ownerKey, payerKey}, false, 0},
		{"wrong credit destination", []sdk.Msg{credit}, payer, nil, []cryptotypes.PrivKey{ownerKey, payerKey}, true, 0},
		{"nested authz", []sdk.Msg{&exec}, nil, nil, []cryptotypes.PrivKey{otherKey}, true, 0},
		{"stored group execution", nil, nil, nil, []cryptotypes.PrivKey{otherKey}, false, 0},
		{"group proposal", []sdk.Msg{proposal}, nil, nil, []cryptotypes.PrivKey{otherKey}, true, 0},
		{"fee grant with listed grantee", []sdk.Msg{grant}, nil, nil, []cryptotypes.PrivKey{otherKey}, true, 0},
		{"fee grant with listed granter", []sdk.Msg{banktypes.NewMsgSend(other, recovery, coins(1))}, nil, owner, []cryptotypes.PrivKey{otherKey}, true, 0},
		{"withdraw address alone", []sdk.Msg{reset}, payer, nil, []cryptotypes.PrivKey{ownerKey, payerKey}, false, 0},
		{"withdraw address bundled", []sdk.Msg{reset, send}, payer, nil, []cryptotypes.PrivKey{ownerKey, payerKey}, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, ctx := signedApp(t, 2, otherKey, ownerKey, payerKey, recoveryKey)
			blockTime := ctx.BlockTime()
			creditStore := seedCredits(t, a, ctx, owner)
			if tc.granter != nil {
				require.NoError(t, a.FeeGrantKeeper.GrantAllowance(ctx, tc.granter, other, &feegrant.BasicAllowance{SpendLimit: coins(2000)}))
			}
			before := a.BankKeeper.GetBalance(ctx, owner, "uregen")
			payerBefore := a.BankKeeper.GetBalance(ctx, payer, "uregen")
			recoveryBefore := a.BankKeeper.GetBalance(ctx, recovery, "uregen")
			messages := tc.messages
			groupExecution := messages == nil
			if groupExecution {
				messages = []sdk.Msg{storedGroupExecution(t, a, ctx, owner, other, send)}
			}
			if tc.name == "nested authz" {
				require.NoError(t, a.AuthzKeeper.SaveGrant(ctx, other, owner, authz.NewGenericAuthorization(sdk.MsgTypeURL(send)), nil))
			}
			tx := signedTx(t, a, ctx, messages, tc.payer, tc.granter, tc.keys...)
			result, err := a.FinalizeBlock(&abci.RequestFinalizeBlock{Height: 2, Time: blockTime, Txs: [][]byte{tx}})
			require.NoError(t, err)
			require.Len(t, result.TxResults, 1)
			if tc.rejected {
				require.NotZero(t, result.TxResults[0].Code)
				require.Equal(t, "recoverylock", result.TxResults[0].Codespace, result.TxResults[0].Log)
			} else {
				require.Zero(t, result.TxResults[0].Code, result.TxResults[0].Log)
			}
			after := a.NewContext(false)
			require.Equal(t, before.Amount.Sub(math.NewInt(tc.ownerDiff)), a.BankKeeper.GetBalance(after, owner, "uregen").Amount)
			if _, ok := messages[0].(*banktypes.MsgMultiSend); ok {
				require.Equal(t, recoveryBefore.Amount.AddRaw(tc.ownerDiff), a.BankKeeper.GetBalance(after, recovery, "uregen").Amount)
			}
			if groupExecution {
				found := false
				for _, event := range result.TxResults[0].Events {
					if event.Type == "cosmos.group.v1.EventExec" {
						groupEvent, err := sdk.ParseTypedEvent(event)
						require.NoError(t, err)
						execution, ok := groupEvent.(*group.EventExec)
						require.True(t, ok)
						require.Equal(t, group.PROPOSAL_EXECUTOR_RESULT_FAILURE, execution.Result)
						require.Contains(t, execution.Logs, "listed accounts require a top-level recovery message")
						found = true
					}
				}
				require.True(t, found)
			}
			if messages[0] == creditRecovery {
				balance, err := creditStore.BatchBalanceTable().Get(after, recovery, 1)
				require.NoError(t, err)
				require.Equal(t, "1", balance.TradableAmount)
			}
			if tc.rejected {
				require.Equal(t, payerBefore, a.BankKeeper.GetBalance(after, payer, "uregen"))
			} else if tc.payer != nil {
				require.Equal(t, payerBefore.Amount.SubRaw(750), a.BankKeeper.GetBalance(after, payer, "uregen").Amount)
			}
		})
	}
}
