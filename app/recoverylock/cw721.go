package recoverylock

import (
	"context"
	"encoding/hex"
	"encoding/json"

	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"

	storetypes "cosmossdk.io/store/types"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// CW721OwnerQueryGas is the gas limit of the owner_of query that
// checkCW721Approval makes. The gas the query uses, at most this limit, is
// charged to the transaction's gas meter.
const CW721OwnerQueryGas = 1_000_000

// ContractQuerier is the part of the wasm keeper the cw721 check needs.
type ContractQuerier interface {
	GetContractInfo(ctx context.Context, contractAddr sdk.AccAddress) *wasmtypes.ContractInfo
	GetCodeInfo(ctx context.Context, codeID uint64) *wasmtypes.CodeInfo
	QuerySmart(ctx context.Context, contractAddr sdk.AccAddress, req []byte) ([]byte, error)
}

// SetContractQuerier sets the wasm keeper, which is built after the lock.
func (l *Lock) SetContractQuerier(q ContractQuerier) { l.querier = q }

var cw721Moves = []string{"transfer_nft", "send_nft", "burn"}

// supportsCW721 identifies the current cw721-base v0.16.0 and v0.18.0 release code.
func (l *Lock) supportsCW721(ctx sdk.Context, contract sdk.AccAddress) bool {
	info := l.querier.GetContractInfo(ctx, contract)
	if info == nil {
		return false
	}
	code := l.querier.GetCodeInfo(ctx, info.CodeID)
	if code == nil {
		return false
	}
	switch hex.EncodeToString(code.CodeHash) {
	case "d5fa68c6dcf210fd14e556a21d2f7a4976933da33caa97348ad99e0ec4373d9f",
		"ba81e10d053814f1dfbb92f20f77ce1cccf64b27b639db9e2afa8ab5d6ea3cf7":
		return true
	default:
		return false
	}
}

// checkCW721Approval refuses transfers and burns of listed owners' CW721
// tokens. It queries ownership in the current execution context.
func (l *Lock) checkCW721Approval(ctx sdk.Context, msg sdk.Msg) error {
	execute, ok := msg.(*wasmtypes.MsgExecuteContract)
	if !ok || l.querier == nil {
		return nil
	}
	if sender, err := l.AddrBytes(execute.Sender); err == nil && l.Cfg.IsListed(sender) {
		return nil
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(execute.Msg, &top) != nil {
		return nil
	}
	for _, move := range cw721Moves {
		raw, ok := top[move]
		if !ok {
			continue
		}
		var body map[string]json.RawMessage
		if json.Unmarshal(raw, &body) != nil || body == nil {
			return lockedf("cw721 %s requires an object body", move)
		}
		var tokenID string
		if json.Unmarshal(body["token_id"], &tokenID) != nil {
			continue
		}
		contract, err := l.AddrBytes(execute.Contract)
		if err != nil {
			continue
		}
		owner, ok := l.cw721Owner(ctx, contract, tokenID)
		if !ok && l.supportsCW721(ctx, contract) {
			return lockedf("cw721 %s requires a conclusive token owner", move)
		}
		if !ok || !l.Cfg.IsListed(owner) {
			continue
		}
		return lockedf("cw721 %s of a token of a listed owner is not allowed", move)
	}
	return nil
}

// cw721Owner returns the owner of tokenID from an owner_of smart query. The
// query runs on a gas meter limited to CW721OwnerQueryGas, and the gas it
// used (the limit if it ran out) is then charged to the context's gas meter.
// It runs with an empty set of contracts loaded in the transaction, so it
// neither gets nor gives the wasm discount for a contract already loaded in
// this transaction, and the gas of everything else in the transaction stays
// as it is without the lock.
func (l *Lock) cw721Owner(ctx sdk.Context, contract sdk.AccAddress, tokenID string) (owner []byte, ok bool) {
	req, err := json.Marshal(map[string]map[string]string{"owner_of": {"token_id": tokenID}})
	if err != nil {
		return nil, false
	}
	meter := storetypes.NewGasMeter(CW721OwnerQueryGas)
	qctx := wasmtypes.WithTxContracts(ctx.WithGasMeter(meter), wasmtypes.NewTxContracts())
	res, err := l.querySmart(qctx, contract, req)
	ctx.GasMeter().ConsumeGas(meter.GasConsumedToLimit(), "recovery lock: cw721 owner_of query")
	if err != nil {
		return nil, false
	}
	var resp struct {
		Owner string `json:"owner"`
	}
	if json.Unmarshal(res, &resp) != nil {
		return nil, false
	}
	owner, err = l.AddrBytes(resp.Owner)
	return owner, err == nil && len(owner) != 0
}

// querySmart runs the query and turns an out of gas panic of the query's own
// gas meter into an error. Any other panic is passed on.
func (l *Lock) querySmart(ctx sdk.Context, contract sdk.AccAddress, req []byte) (res []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			oog, isOOG := r.(storetypes.ErrorOutOfGas)
			if !isOOG {
				panic(r)
			}
			err = lockedf("owner_of query out of gas: %s", oog.Descriptor)
		}
	}()
	return l.querier.QuerySmart(ctx, contract, req)
}
