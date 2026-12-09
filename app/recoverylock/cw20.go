package recoverylock

import (
	"encoding/json"

	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

var cw20Spends = []string{"transfer_from", "send_from", "burn_from"}

// checkCW20Allowance refuses allowance use on a listed owner's CW20 tokens.
func (l *Lock) checkCW20Allowance(msg sdk.Msg) error {
	execute, ok := msg.(*wasmtypes.MsgExecuteContract)
	if !ok {
		return nil
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(execute.Msg, &top) != nil {
		return nil
	}
	for _, spend := range cw20Spends {
		raw, ok := top[spend]
		if !ok {
			continue
		}
		var body map[string]json.RawMessage
		if json.Unmarshal(raw, &body) != nil || body == nil {
			return lockedf("cw20 %s requires an object body", spend)
		}
		if !l.listedField(body, "owner") {
			continue
		}
		return lockedf("cw20 %s of a listed owner is not allowed", spend)
	}
	return nil
}

// listedField reports whether body[key] is a string holding a listed address.
func (l *Lock) listedField(body map[string]json.RawMessage, key string) bool {
	addr, ok := l.addressField(body, key)
	return ok && l.Cfg.IsListed(addr)
}

func (l *Lock) addressField(body map[string]json.RawMessage, key string) ([]byte, bool) {
	var s string
	if json.Unmarshal(body[key], &s) != nil {
		return nil, false
	}
	addr, err := l.AddrBytes(s)
	return addr, err == nil
}
