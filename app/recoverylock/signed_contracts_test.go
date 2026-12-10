//go:build recoverylock_test

package recoverylock_test

import (
	"context"

	storetypes "cosmossdk.io/store/types"
	"fmt"
	"os"
	"testing"
	"time"

	wasmkeeper "github.com/CosmWasm/wasmd/x/wasm/keeper"
	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/regen-network/regen-ledger/v7/app"
	"github.com/regen-network/regen-ledger/v7/app/recoverylock"
	"github.com/stretchr/testify/require"
)

func installContract(t *testing.T, a *app.RegenApp, ctx sdk.Context, creator sdk.AccAddress, code []byte, label, init string) sdk.AccAddress {
	t.Helper()
	keeper := wasmkeeper.NewGovPermissionKeeper(&a.WasmKeeper)
	id, _, err := keeper.Create(ctx, creator, code, nil)
	require.NoError(t, err)
	addr, _, err := keeper.Instantiate(ctx, id, creator, nil, []byte(init), label, nil)
	require.NoError(t, err)
	return addr
}

func wasmExecute(contract, sender sdk.AccAddress, msg string) *wasmtypes.MsgExecuteContract {
	return &wasmtypes.MsgExecuteContract{Sender: sender.String(), Contract: contract.String(), Msg: []byte(msg)}
}

func TestSignedWasmApprovals(t *testing.T) {
	ownerKey := testKey("listed-0")
	operatorKey := secp256k1.GenPrivKey()
	owner, operator := testAddr(ownerKey), testAddr(operatorKey)
	a, ctx := signedApp(t, 1, ownerKey, operatorKey)
	cw721Code, err := os.ReadFile("testdata/cw721_base.wasm")
	require.NoError(t, err)
	cw20Code, err := os.ReadFile("testdata/cw20_base.wasm")
	require.NoError(t, err)
	nft := installContract(t, a, ctx, operator, cw721Code, "cw721-base",
		fmt.Sprintf(`{"name":"Collection","symbol":"NFT","minter":%q}`, operator.String()))
	cw20 := installContract(t, a, ctx, operator, cw20Code, "cw20-base",
		fmt.Sprintf(`{"name":"Token","symbol":"TOK","decimals":6,"initial_balances":[{"address":%q,"amount":"10"}]}`, owner.String()))
	keeper := wasmkeeper.NewDefaultPermissionKeeper(&a.WasmKeeper)
	for _, item := range []struct {
		contract, sender sdk.AccAddress
		message          string
	}{
		{nft, operator, fmt.Sprintf(`{"mint":{"token_id":"listed","owner":%q,"extension":{}}}`, owner.String())},
		{nft, operator, fmt.Sprintf(`{"mint":{"token_id":"unlisted","owner":%q,"extension":{}}}`, operator.String())},
		{nft, owner, fmt.Sprintf(`{"approve":{"spender":%q,"token_id":"listed"}}`, operator.String())},
		{cw20, owner, fmt.Sprintf(`{"increase_allowance":{"spender":%q,"amount":"3"}}`, operator.String())},
	} {
		_, err := keeper.Execute(ctx, item.contract, item.sender, []byte(item.message), nil)
		require.NoError(t, err)
	}
	first, err := a.FinalizeBlock(&abci.RequestFinalizeBlock{Height: 1, Time: ctx.BlockTime()})
	require.NoError(t, err)
	require.Empty(t, first.TxResults)
	_, err = a.Commit()
	require.NoError(t, err)

	for i, tc := range []struct {
		contract       sdk.AccAddress
		msg, errorText string
	}{
		{cw20, fmt.Sprintf(`{"transfer_from":{"owner":%q,"recipient":%q,"amount":"2"}}`, owner.String(), operator.String()), "listed"},
		{nft, `{"burn":{"token_id":"listed"}}`, "listed owner"},
		{nft, fmt.Sprintf(`{"transfer_nft":{"token_id":"listed","recipient":%q}}`, operator.String()), "listed owner"},
		{nft, fmt.Sprintf(`{"send_nft":{"token_id":"listed","contract":%q,"msg":""}}`, nft.String()), "listed owner"},
		{nft, fmt.Sprintf(`{"send_nft":{"token_id":"missing","contract":%q,"msg":""}}`, nft.String()), "conclusive token owner"},
		{nft, `{"burn":{"token_id":"unlisted"}}`, ""},
	} {
		result := signedBlock(t, a, int64(i)+2, operatorKey, wasmExecute(tc.contract, operator, tc.msg))
		if tc.errorText == "" {
			require.Zero(t, result.Code, result.Log)
		} else {
			require.Equal(t, "recoverylock", result.Codespace, result.Log)
			require.Contains(t, result.Log, tc.errorText)
		}
	}
	header := cmtproto.Header{ChainID: testChain, Height: 7, Time: time.Unix(107, 0).UTC()}
	after := wasmtypes.WithTxContracts(a.NewUncachedContext(false, header), wasmtypes.NewTxContracts())
	ownerResult, err := a.WasmKeeper.QuerySmart(after, nft, []byte(`{"owner_of":{"token_id":"listed"}}`))
	require.NoError(t, err)
	require.Contains(t, string(ownerResult), owner.String())
	balance, err := a.WasmKeeper.QuerySmart(after, cw20, []byte(fmt.Sprintf(`{"balance":{"address":%q}}`, owner.String())))
	require.NoError(t, err)
	require.JSONEq(t, `{"balance":"10"}`, string(balance))
}

// fixtureOwnerQuerier supplies a supported identity for the response fixture.
// The wasm keeper runs every smart query with the lock's gas meter.
type fixtureOwnerQuerier struct {
	*wasmkeeper.Keeper
}

func (q fixtureOwnerQuerier) GetCodeInfo(ctx context.Context, id uint64) *wasmtypes.CodeInfo {
	info := *q.Keeper.GetCodeInfo(ctx, id)
	info.CodeHash = []byte{
		0xba, 0x81, 0xe1, 0x0d, 0x05, 0x38, 0x14, 0xf1, 0xdf, 0xbb, 0x92, 0xf2, 0x0f, 0x77, 0xce, 0x1c,
		0xcc, 0xf6, 0x4b, 0x27, 0xb6, 0x39, 0xdb, 0x9e, 0x2a, 0xfa, 0x8a, 0xb5, 0xd6, 0xea, 0x3c, 0xf7,
	}
	return &info
}

func TestWasmOwnerQueryFailures(t *testing.T) {
	senderKey := secp256k1.GenPrivKey()
	sender := testAddr(senderKey)
	a, ctx := signedApp(t, 2, senderKey)
	code, err := os.ReadFile("testdata/owner_query.wasm")
	require.NoError(t, err)
	contract := installContract(t, a, ctx, sender, code, "owner-query", "{}")
	ac := a.AccountKeeper.AddressCodec()
	cfg, err := recoverylock.Config(testChain, ac, a.BlockAddresses(), nil)
	require.NoError(t, err)
	lock := recoverylock.New(cfg, a.AppCodec(), ac, nil, nil)
	lock.SetContractQuerier(fixtureOwnerQuerier{Keeper: &a.WasmKeeper})

	for _, tc := range []struct {
		token, response string
	}{
		{token: "malformed", response: `{"owner":0}`},
		{token: "empty", response: `{"owner":""}`},
		{token: "gas"},
	} {
		t.Run(tc.token, func(t *testing.T) {
			if tc.response != "" {
				query := []byte(fmt.Sprintf(`{"owner_of":{"token_id":%q}}`, tc.token))
				queryCtx := wasmtypes.WithTxContracts(ctx, wasmtypes.NewTxContracts())
				response, err := a.WasmKeeper.QuerySmart(queryCtx, contract, query)
				require.NoError(t, err)
				require.JSONEq(t, tc.response, string(response))
			}
			meter := storetypes.NewGasMeter(2 * recoverylock.CW721OwnerQueryGas)
			testCtx := ctx.WithGasMeter(meter)
			msg := wasmExecute(contract, sender, fmt.Sprintf(`{"burn":{"token_id":%q}}`, tc.token))
			require.ErrorIs(t, recoverylock.CheckCW721Approval(lock, testCtx, msg), recoverylock.ErrLocked)
			require.Positive(t, meter.GasConsumed())
			if tc.token == "gas" {
				require.GreaterOrEqual(t, meter.GasConsumed(), storetypes.Gas(recoverylock.CW721OwnerQueryGas))
			} else {
				require.Less(t, meter.GasConsumed(), storetypes.Gas(recoverylock.CW721OwnerQueryGas))
			}
		})
	}
}
