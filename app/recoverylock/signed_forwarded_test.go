//go:build recoverylock_test

package recoverylock_test

import (
	"encoding/base64"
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
	"github.com/stretchr/testify/require"
)

func TestSignedWasmForwardedApprovals(t *testing.T) {
	ownerKey := testKey("listed-0")
	operatorKey := secp256k1.GenPrivKey()
	owner, operator := testAddr(ownerKey), testAddr(operatorKey)
	a, ctx := signedApp(t, 1, ownerKey, operatorKey)

	install := func(name, init string) sdk.AccAddress {
		code, err := os.ReadFile("testdata/" + name + ".wasm")
		require.NoError(t, err)
		return installContract(t, a, ctx, operator, code, name, init)
	}
	forwarder := install("cw1_whitelist", fmt.Sprintf(`{"admins":[%q],"mutable":false}`, operator.String()))
	receiver := install("owner_query", `{}`)
	cw20 := install("cw20_base", fmt.Sprintf(
		`{"name":"Token","symbol":"TOK","decimals":6,"initial_balances":[{"address":%q,"amount":"10"}]}`, owner.String()))
	nft := install("cw721_base", fmt.Sprintf(`{"name":"Collection","symbol":"NFT","minter":%q}`, operator.String()))

	keeper := wasmkeeper.NewDefaultPermissionKeeper(&a.WasmKeeper)
	_, err := keeper.Execute(ctx, cw20, owner, []byte(fmt.Sprintf(
		`{"increase_allowance":{"spender":%q,"amount":"3"}}`, forwarder.String())), nil)
	require.NoError(t, err)
	_, err = keeper.Execute(ctx, nft, operator, []byte(fmt.Sprintf(
		`{"mint":{"token_id":"listed","owner":%q,"extension":{}}}`, owner.String())), nil)
	require.NoError(t, err)
	_, err = keeper.Execute(ctx, nft, owner, []byte(fmt.Sprintf(
		`{"approve":{"spender":%q,"token_id":"listed"}}`, forwarder.String())), nil)
	require.NoError(t, err)
	_, err = a.FinalizeBlock(&abci.RequestFinalizeBlock{Height: 1, Time: ctx.BlockTime()})
	require.NoError(t, err)
	_, err = a.Commit()
	require.NoError(t, err)

	for _, tc := range []struct {
		action   string
		contract sdk.AccAddress
		msg      string
	}{
		{"transfer_from", cw20, fmt.Sprintf(`{"transfer_from":{"owner":%q,"recipient":%q,"amount":"1"}}`, owner.String(), operator.String())},
		{"send_from", cw20, fmt.Sprintf(`{"send_from":{"owner":%q,"contract":%q,"amount":"1","msg":""}}`, owner.String(), receiver.String())},
		{"burn_from", cw20, fmt.Sprintf(`{"burn_from":{"owner":%q,"amount":"1"}}`, owner.String())},
		{"transfer_nft", nft, fmt.Sprintf(`{"transfer_nft":{"token_id":"listed","recipient":%q}}`, operator.String())},
		{"send_nft", nft, fmt.Sprintf(`{"send_nft":{"token_id":"listed","contract":%q,"msg":""}}`, receiver.String())},
		{"burn", nft, `{"burn":{"token_id":"listed"}}`},
	} {
		t.Run(tc.action, func(t *testing.T) {
			forward := fmt.Sprintf(`{"execute":{"msgs":[{"wasm":{"execute":{"contract_addr":%q,"msg":%q,"funds":[]}}}]}}`,
				tc.contract.String(), base64.StdEncoding.EncodeToString([]byte(tc.msg)))
			height := a.LastBlockHeight() + 1
			result := signedBlock(t, a, height, operatorKey, wasmExecute(forwarder, operator, forward))
			require.NotZero(t, result.Code, result.Log)
			require.Contains(t, result.Log, tc.action)
			require.Contains(t, result.Log, "listed owner")

			header := cmtproto.Header{ChainID: testChain, Height: height, Time: time.Unix(100+height, 0).UTC()}
			after := wasmtypes.WithTxContracts(a.NewUncachedContext(false, header), wasmtypes.NewTxContracts())
			for _, balance := range []struct {
				address sdk.AccAddress
				amount  string
			}{{owner, "10"}, {operator, "0"}, {forwarder, "0"}, {receiver, "0"}} {
				query := fmt.Sprintf(`{"balance":{"address":%q}}`, balance.address.String())
				actual, err := a.WasmKeeper.QuerySmart(after, cw20, []byte(query))
				require.NoError(t, err)
				require.JSONEq(t, fmt.Sprintf(`{"balance":%q}`, balance.amount), string(actual))
			}
			actual, err := a.WasmKeeper.QuerySmart(after, nft, []byte(`{"owner_of":{"token_id":"listed"}}`))
			require.NoError(t, err)
			require.JSONEq(t, fmt.Sprintf(`{"owner":%q,"approvals":[{"spender":%q,"expires":{"never":{}}}]}`,
				owner.String(), forwarder.String()), string(actual))
		})
	}
}
