package recoverylock

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"
	wasmvmtypes "github.com/CosmWasm/wasmvm/v2/types"
	authcodec "github.com/cosmos/cosmos-sdk/codec/address"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/regen-network/regen-ledger/v7/app/recoverylock/core"
	"github.com/stretchr/testify/require"
)

type tokenOwner struct{ address string }

func (*tokenOwner) GetContractInfo(context.Context, sdk.AccAddress) *wasmtypes.ContractInfo {
	return nil
}

func (*tokenOwner) GetCodeInfo(context.Context, uint64) *wasmtypes.CodeInfo { return nil }

func (o *tokenOwner) QuerySmart(context.Context, sdk.AccAddress, []byte) ([]byte, error) {
	return json.Marshal(struct {
		Owner string `json:"owner"`
	}{Owner: o.address})
}

func TestWasmAllowances(t *testing.T) {
	ac := authcodec.NewBech32Codec(AccountPrefix)
	listed, err := ac.StringToBytes(knownTestAccounts[0])
	require.NoError(t, err)
	payer, err := ac.StringToBytes(feePayers[0])
	require.NoError(t, err)
	recovery, err := ac.StringToBytes(recoveryAddress)
	require.NoError(t, err)
	cfg, err := core.NewConfig([][]byte{listed}, recovery, [][]byte{payer}, 2, 1000)
	require.NoError(t, err)
	l := New(cfg, nil, ac, nil, nil)
	ctx := sdk.Context{}.WithContext(context.Background()).WithBlockHeight(2).WithBlockTime(time.Unix(102, 0).UTC()).
		WithGasMeter(storetypes.NewGasMeter(2 * CW721OwnerQueryGas))

	for _, action := range []string{"transfer_from", "send_from", "burn_from"} {
		t.Run(action, func(t *testing.T) {
			payload, err := json.Marshal(map[string]map[string]string{
				action: {"owner": knownTestAccounts[0], "recipient": recoveryAddress, "contract": recoveryAddress},
			})
			require.NoError(t, err)
			require.ErrorIs(t, l.checkCW20Allowance(&wasmtypes.MsgExecuteContract{Sender: feePayers[0], Msg: payload}), ErrLocked)
		})
	}
	nft := &wasmtypes.MsgExecuteContract{
		Sender: feePayers[0], Contract: knownTestAccounts[1],
		Msg: []byte(`{"transfer_nft":{"token_id":"credit","recipient":"` + recoveryAddress + `"}}`),
	}
	owner := &tokenOwner{address: feePayers[1]}
	l.SetContractQuerier(owner)
	require.NoError(t, l.checkCW721Approval(ctx, nft))
	owner.address = knownTestAccounts[0]
	require.ErrorIs(t, l.checkCW721Approval(ctx, nft), ErrLocked)

	t.Run("malformed action bodies", func(t *testing.T) {
		owner.address = feePayers[1]
		for _, tc := range []struct {
			payload string
			locked  bool
		}{
			{`{"transfer_from":["` + knownTestAccounts[0] + `","` + recoveryAddress + `","100"]}`, true},
			{`{"send_from":null}`, true},
			{`{"burn_from":"unexpected"}`, true},
			{`{"transfer_nft":["credit","` + recoveryAddress + `"]}`, true},
			{`{"send_nft":null}`, true},
			{`{"burn":0}`, true},
			{`{"custom_action":{"transfer_from":[],"burn":[]}}`, false},
			{`{"custom_action":[]}`, false},
			{`{"burn":{"amount":"1"}}`, false},
			{`{"transfer_from":{"owner":"` + feePayers[1] + `","recipient":"` + recoveryAddress + `","amount":"1"}}`, false},
			{string(nft.Msg), false},
		} {
			t.Run(tc.payload, func(t *testing.T) {
				msg := &wasmtypes.MsgExecuteContract{
					Sender: feePayers[0], Contract: knownTestAccounts[1], Msg: []byte(tc.payload),
				}
				err := l.checkCW20Allowance(msg)
				if err == nil {
					err = l.checkCW721Approval(ctx, msg)
				}
				if tc.locked {
					require.ErrorIs(t, err, ErrLocked)
				} else {
					require.NoError(t, err)
				}
			})
		}
	})

	_, _, _, err = (WasmMessenger{Lock: l}).DispatchMsg(ctx, listed, "", wasmvmtypes.CosmosMsg{})
	require.ErrorIs(t, err, ErrLocked)
}

type ownerQueryFixture struct {
	result string
	err    error
	gas    storetypes.Gas
}

func (q ownerQueryFixture) GetContractInfo(context.Context, sdk.AccAddress) *wasmtypes.ContractInfo {
	return &wasmtypes.ContractInfo{CodeID: 1}
}

func (q ownerQueryFixture) GetCodeInfo(context.Context, uint64) *wasmtypes.CodeInfo {
	checksum, err := hex.DecodeString("ba81e10d053814f1dfbb92f20f77ce1cccf64b27b639db9e2afa8ab5d6ea3cf7")
	if err != nil {
		panic(err)
	}
	return &wasmtypes.CodeInfo{CodeHash: checksum}
}

func (q ownerQueryFixture) QuerySmart(ctx context.Context, _ sdk.AccAddress, _ []byte) ([]byte, error) {
	sdk.UnwrapSDKContext(ctx).GasMeter().ConsumeGas(q.gas, "owner fixture")
	return []byte(q.result), q.err
}

func TestInconclusiveCW721Owner(t *testing.T) {
	ac := authcodec.NewBech32Codec(AccountPrefix)
	recovery, err := ac.StringToBytes(recoveryAddress)
	require.NoError(t, err)
	payer, err := ac.StringToBytes(feePayers[0])
	require.NoError(t, err)
	listed, err := ac.StringToBytes(knownTestAccounts[0])
	require.NoError(t, err)
	cfg, err := core.NewConfig([][]byte{listed}, recovery, [][]byte{payer}, 2, 1000)
	require.NoError(t, err)
	l := New(cfg, nil, ac, nil, nil)
	for _, tc := range []struct {
		name    string
		query   ownerQueryFixture
		charged storetypes.Gas
	}{
		{name: "query error", query: ownerQueryFixture{err: errors.New("query failed"), gas: 1}, charged: 1},
		{name: "out of gas", query: ownerQueryFixture{gas: CW721OwnerQueryGas + 1}, charged: CW721OwnerQueryGas},
		{name: "malformed JSON", query: ownerQueryFixture{result: `{"owner":0}`}},
		{name: "invalid address", query: ownerQueryFixture{result: `{"owner":"invalid"}`}},
		{name: "empty address", query: ownerQueryFixture{result: `{"owner":""}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l.SetContractQuerier(tc.query)
			for _, action := range cw721Moves {
				ctx := sdk.Context{}.WithContext(context.Background()).WithGasMeter(storetypes.NewGasMeter(2 * CW721OwnerQueryGas))
				msg := &wasmtypes.MsgExecuteContract{Sender: feePayers[0], Contract: knownTestAccounts[1],
					Msg: []byte(`{"` + action + `":{"token_id":"credit"}}`)}
				require.ErrorIs(t, l.checkCW721Approval(ctx, msg), ErrLocked)
				require.Equal(t, tc.charged, ctx.GasMeter().GasConsumed())
			}
		})
	}
}
