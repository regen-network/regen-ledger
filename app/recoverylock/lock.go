package recoverylock

import (
	"fmt"

	"cosmossdk.io/core/address"
	errorsmod "cosmossdk.io/errors"

	"cosmossdk.io/x/feegrant"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"
	gov "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/cosmos/cosmos-sdk/x/group"

	"github.com/regen-network/regen-ledger/v7/app/recoverylock/core"
)

// ErrLocked is returned for everything the lock rejects by rule. Messages
// whose signers or wrapped messages cannot be decoded are refused with
// ErrInvalidRequest.
var ErrLocked = errorsmod.Register("recoverylock", 1, "recovery lock")

// Lock bundles configuration, rules and the codecs it needs.
type Lock struct {
	Cfg   *core.Config
	Rules *core.Registry
	cdc   codec.Codec
	addr  address.Codec
	// lastHeight returns the latest committed height (baseapp
	// LastBlockHeight). Used only in CheckTx when the context height is 0,
	// which happens right after a node restart.
	lastHeight func() int64
	// querier answers the cw721 owner_of query (SetContractQuerier).
	querier ContractQuerier
	market  SellOrderReader
}

// New builds a lock with the standard rules registered (bank send and
// multi-send to the recovery address, undelegate, withdraw delegator reward,
// set withdraw address, credit sends and authz grant revocation).
// Chains add their own exit rules on top.
func New(cfg *core.Config, cdc codec.Codec, accAddr address.Codec, distr DistrReader, lastHeight func() int64) *Lock {
	l := &Lock{Cfg: cfg, Rules: core.NewRegistry(), cdc: cdc, addr: accAddr, lastHeight: lastHeight}
	registerStandardRules(l, distr)
	return l
}

// AddrBytes decodes a bech32 account address with the chain's codec.
func (l *Lock) AddrBytes(s string) ([]byte, error) { return l.addr.StringToBytes(s) }

// AddrString encodes account address bytes with the chain's codec.
func (l *Lock) AddrString(b []byte) (string, error) { return l.addr.BytesToString(b) }

// active is the single entry check used by every component. In block
// execution it uses the block height and block time. In CheckTx the context
// carries the last committed height (0 right after a restart, then the
// committed height is used), so the next block is that height + 1; if the
// block time is unknown, expiry is ignored. Both only make the mempool
// stricter, never consensus.
func (l *Lock) active(ctx sdk.Context) bool {
	if l == nil || l.Cfg == nil {
		return false
	}
	if !ctx.IsCheckTx() {
		return l.Cfg.Active(ctx.BlockHeight(), ctx.BlockTime().Unix())
	}
	h := ctx.BlockHeight()
	if h == 0 && l.lastHeight != nil {
		h = l.lastHeight()
	}
	h++
	if ctx.BlockTime().IsZero() {
		return l.Cfg.HeightActive(h)
	}
	return l.Cfg.Active(h, ctx.BlockTime().Unix())
}

// checkMsg checks the signers and policy of a message and its nested messages.
func (l *Lock) checkMsg(ctx sdk.Context, msg sdk.Msg, depth int) (bool, error) {
	if depth > 16 {
		return false, lockedf("message nesting exceeds the recovery lock limit")
	}
	if err := l.checkFeeGrant(msg); err != nil {
		return false, err
	}
	signers, _, err := l.cdc.GetMsgV1Signers(msg)
	if err != nil {
		if depth <= 1 {
			return false, errorsmod.Wrap(sdkerrors.ErrInvalidRequest, err.Error())
		}
		signers = nil
	}
	involved := false
	for _, s := range signers {
		if !l.Cfg.IsListed(s) {
			continue
		}
		involved = true
		if depth != 0 {
			return true, lockedf("listed accounts require a top-level recovery message")
		}
		if err := l.checkRule(ctx, msg, s); err != nil {
			return true, err
		}
	}
	if err := l.checkCW20Allowance(msg); err != nil {
		return involved, err
	}
	inner, err := wrappedMessages(msg)
	if err != nil {
		return involved, errorsmod.Wrap(sdkerrors.ErrInvalidRequest, err.Error())
	}
	for _, m := range inner {
		sub, err := l.checkMsg(ctx, m, depth+1)
		involved = involved || sub
		if err != nil {
			return involved, err
		}
	}
	return involved, nil
}

func wrappedMessages(msg sdk.Msg) ([]sdk.Msg, error) {
	switch m := msg.(type) {
	case *authz.MsgExec:
		return m.GetMessages()
	case *group.MsgSubmitProposal:
		return m.GetMsgs()
	case *gov.MsgSubmitProposal:
		return m.GetMsgs()
	default:
		return nil, nil
	}
}

func (l *Lock) checkFeeGrant(msg sdk.Msg) error {
	var granter, grantee string
	switch m := msg.(type) {
	case *feegrant.MsgGrantAllowance:
		granter, grantee = m.Granter, m.Grantee
	case *feegrant.MsgRevokeAllowance:
		granter, grantee = m.Granter, m.Grantee
	default:
		return nil
	}
	for _, field := range []string{granter, grantee} {
		addr, err := l.AddrBytes(field)
		if err == nil && l.Cfg.IsListed(addr) {
			return lockedf("fee grants involving listed accounts are not allowed")
		}
	}
	return nil
}

// checkRule applies the rule registered for the type of msg to the listed
// signer.
func (l *Lock) checkRule(ctx sdk.Context, msg sdk.Msg, signer []byte) error {
	if err := l.Rules.Check(l.Cfg, ctx, sdk.MsgTypeURL(msg), msg, signer); err != nil {
		return errorsmod.Wrap(ErrLocked, err.Error())
	}
	return nil
}

// checkDispatch refuses a message with a listed signer in internal dispatch.
// The messages wrapped in an authz MsgExec are checked when authz dispatches
// each of them through the same router.
func (l *Lock) checkDispatch(ctx sdk.Context, msg sdk.Msg) error {
	if _, err := l.checkMsg(ctx, msg, 1); err != nil {
		return err
	}
	return l.checkCW721Approval(ctx, msg)
}

func lockedf(format string, a ...any) error {
	return errorsmod.Wrap(ErrLocked, fmt.Sprintf(format, a...))
}

// checkExecution checks the signed recovery message against current state.
// Internal dispatch has no authorization to execute a listed signer's message.
func (l *Lock) checkExecution(ctx sdk.Context, msg sdk.Msg) error {
	if err := l.checkSellOrders(ctx, msg); err != nil {
		return err
	}
	authorized, _ := ctx.Value(authorizedMessagesKey{}).([]sdk.Msg)
	for _, top := range authorized {
		if top == msg {
			if _, err := l.checkMsg(ctx, msg, 0); err != nil {
				return err
			}
			return l.checkCW721Approval(ctx, msg)
		}
	}
	return l.checkDispatch(ctx, msg)
}
