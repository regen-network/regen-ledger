package recoverylock

import (
	"context"
	"slices"

	"google.golang.org/grpc"

	gogogrpc "github.com/cosmos/gogoproto/grpc"

	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

// SendRestriction permits listed bank debits to the recovery address
// inside a signed recovery bank message.
func (l *Lock) SendRestriction() banktypes.SendRestrictionFn {
	return func(ctx context.Context, from, to sdk.AccAddress, _ sdk.Coins) (sdk.AccAddress, error) {
		sctx := sdk.UnwrapSDKContext(ctx)
		if !l.active(sctx) || !l.Cfg.IsListed(from) {
			return to, nil
		}
		if allowed, _ := sctx.Value(bankRecoveryKey{}).(bool); allowed && l.Cfg.IsRecovery(to) {
			return to, nil
		}
		return nil, lockedf("coins of %s require a signed bank recovery message", from)
	}
}

// bankRecoveryKey scopes permission for the bank debit to its message server.
type bankRecoveryKey struct{}

// StakingBank guards liquid coins entering bonded or unbonding pools through
// the staking debit API.
type StakingBank struct {
	stakingtypes.BankKeeper
	L *Lock
}

// DelegateCoinsFromAccountToModule rejects listed delegators while active.
func (b StakingBank) DelegateCoinsFromAccountToModule(ctx context.Context, sender sdk.AccAddress, module string, amt sdk.Coins) error {
	if l := b.L; l.active(sdk.UnwrapSDKContext(ctx)) && l.Cfg.IsListed(sender) {
		return lockedf("%s may not delegate", sender)
	}
	return b.BankKeeper.DelegateCoinsFromAccountToModule(ctx, sender, module, amt)
}

// Router rejects listed signers in internal SDK messages, including nested
// authz messages. Top-level transaction messages use the BaseApp router and
// pass through Decorator, which validates the fee payer, and MsgServices,
// which checks the current state.
type Router struct {
	Inner baseapp.MessageRouter
	L     *Lock
}

// Handler returns the inner handler wrapped with the lock check.
func (r Router) Handler(msg sdk.Msg) baseapp.MsgServiceHandler { return r.wrap(r.Inner.Handler(msg)) }

// HandlerByTypeURL returns the inner handler wrapped with the lock check.
func (r Router) HandlerByTypeURL(typeURL string) baseapp.MsgServiceHandler {
	return r.wrap(r.Inner.HandlerByTypeURL(typeURL))
}

func (r Router) wrap(h baseapp.MsgServiceHandler) baseapp.MsgServiceHandler {
	if h == nil {
		return nil
	}
	return func(ctx sdk.Context, msg sdk.Msg) (*sdk.Result, error) {
		if r.L.active(ctx) {
			if _, err := r.L.checkMsg(ctx, msg, 1); err != nil {
				return nil, err
			}
		}
		return h(ctx, msg)
	}
}

// authorizedMessagesKey identifies recovery messages validated by ante.
type authorizedMessagesKey struct{}

// MsgServices checks recovery rules at the message server boundary.
type MsgServices struct {
	Inner gogogrpc.Server
	L     *Lock
}

func (r MsgServices) RegisterService(service *grpc.ServiceDesc, server any) {
	wrapped := *service
	wrapped.Methods = append([]grpc.MethodDesc(nil), service.Methods...)
	for i := range wrapped.Methods {
		handler := wrapped.Methods[i].Handler
		wrapped.Methods[i].Handler = func(srv any, ctx context.Context, decode func(any) error, next grpc.UnaryServerInterceptor) (any, error) {
			if next == nil {
				if srv == nil || !r.L.active(sdk.UnwrapSDKContext(ctx)) {
					return handler(srv, ctx, decode, nil)
				}
				sdkCtx := messageContext(sdk.UnwrapSDKContext(ctx), nil)
				return handler(srv, sdkCtx, func(req any) error {
					if err := decode(req); err != nil {
						return err
					}
					return r.check(sdkCtx, req)
				}, nil)
			}
			return handler(srv, ctx, decode, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, call grpc.UnaryHandler) (any, error) {
				return next(ctx, req, info, func(ctx context.Context, req any) (any, error) {
					sdkCtx := sdk.UnwrapSDKContext(ctx)
					if !r.L.active(sdkCtx) {
						return call(ctx, req)
					}
					if err := r.check(sdkCtx, req); err != nil {
						return nil, err
					}
					return call(messageContext(sdkCtx, req), req)
				})
			})
		}
	}
	r.Inner.RegisterService(&wrapped, server)
}

func messageContext(ctx sdk.Context, req any) sdk.Context {
	authorized, _ := ctx.Value(authorizedMessagesKey{}).([]sdk.Msg)
	ctx = ctx.WithValue(authorizedMessagesKey{}, []sdk.Msg(nil))
	switch msg := req.(type) {
	case *banktypes.MsgSend:
		return ctx.WithValue(bankRecoveryKey{}, slices.Contains(authorized, sdk.Msg(msg)))
	case *banktypes.MsgMultiSend:
		return ctx.WithValue(bankRecoveryKey{}, slices.Contains(authorized, sdk.Msg(msg)))
	default:
		return ctx.WithValue(bankRecoveryKey{}, false)
	}
}

func (r MsgServices) check(ctx sdk.Context, req any) error {
	msg, ok := req.(sdk.Msg)
	if !ok {
		return lockedf("invalid routed message")
	}
	return r.L.checkExecution(ctx, msg)
}

// Decorator checks recovery policy before the fee deduction.
type Decorator struct{ L *Lock }

// AnteHandle rejects a transaction that involves a listed address (as signer
// of a message at any depth or as fee payer) unless every message with a
// listed signer is allowed and the fee is paid by the configured fee payer
// set, without a fee granter, and is not zero. A listed fee granter of an
// otherwise unlisted transaction is refused by FeeGrants when the fee
// handler uses the allowance.
func (d Decorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	l := d.L
	if !l.active(ctx) {
		return next(ctx, tx, simulate)
	}
	msgs := tx.GetMsgs()
	if len(msgs) == 0 {
		// Nothing to check, and FeePayer() would panic on an empty signer
		// list. baseapp refuses transactions without messages before the
		// ante handler runs.
		return next(ctx, tx, simulate)
	}
	involved := false
	for _, m := range msgs {
		sub, err := l.checkMsg(ctx, m, 0)
		if err != nil {
			return ctx, err
		}
		if sub {
			if _, reset := m.(*distrtypes.MsgSetWithdrawAddress); reset && len(msgs) != 1 {
				return ctx, lockedf("set withdraw address requires its own transaction")
			}
			involved = true
		}
	}
	feeTx, ok := tx.(sdk.FeeTx)
	if !ok {
		if involved {
			return ctx, lockedf("transaction without fee information")
		}
		return next(ctx, tx, simulate)
	}
	payer := feeTx.FeePayer()
	if l.Cfg.IsListed(payer) {
		involved = true
	}
	if involved {
		var explicitPayer, granter string
		if protoTx, ok := tx.(interface{ GetProtoTx() *txtypes.Tx }); ok {
			// Read the granter without calling FeeGranter, which panics on
			// an invalid address.
			fee := protoTx.GetProtoTx().GetAuthInfo().GetFee()
			explicitPayer = fee.GetPayer()
			granter = fee.GetGranter()
		}
		if explicitPayer == "" || !l.Cfg.IsFeePayer(payer) {
			return ctx, lockedf("fee must be paid by one of the configured fee payers")
		}
		if granter != "" {
			return ctx, lockedf("fee grants are not allowed")
		}
		if !feeTx.GetFee().IsAllPositive() {
			return ctx, lockedf("recovery fee must be positive")
		}
		ctx = ctx.WithValue(authorizedMessagesKey{}, msgs)
	}
	return next(ctx, tx, simulate)
}

// FeeGrants refuses fee allowances involving listed accounts while the lock
// is active. The fee handlers call UseGrantedFees only on the routes that
// spend an allowance, so a granter field that a route leaves unused does not
// change the transaction.
type FeeGrants struct {
	ante.FeegrantKeeper
	L *Lock
}

// UseGrantedFees rejects a listed granter or grantee while active.
func (g FeeGrants) UseGrantedFees(ctx context.Context, granter, grantee sdk.AccAddress, fee sdk.Coins, msgs []sdk.Msg) error {
	if l := g.L; l.active(sdk.UnwrapSDKContext(ctx)) && (l.Cfg.IsListed(granter) || l.Cfg.IsListed(grantee)) {
		return lockedf("fee grants of listed accounts are not allowed")
	}
	return g.FeegrantKeeper.UseGrantedFees(ctx, granter, grantee, fee, msgs)
}
