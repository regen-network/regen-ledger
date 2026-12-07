package recoverylock

import (
	"bytes"
	"context"

	regenmath "github.com/regen-network/regen-ledger/types/v2/math"
	credittypes "github.com/regen-network/regen-ledger/x/ecocredit/v4/base/types/v1"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/regen-network/regen-ledger/v7/app/recoverylock/core"
)

// DistrReader is the part of the distribution keeper the rules need.
type DistrReader interface {
	GetDelegatorWithdrawAddr(ctx context.Context, delAddr sdk.AccAddress) (sdk.AccAddress, error)
}

func registerStandardRules(l *Lock, distr DistrReader) {
	// Basket tokens are bank coins. Credit sends transfer tradable credits
	// to the same recovery recipient without retiring them.
	l.Rules.Register(sdk.MsgTypeURL(&credittypes.MsgSend{}), func(c *core.Config, _ any, msg any, _ []byte) error {
		m := msg.(*credittypes.MsgSend)
		to, err := l.AddrBytes(m.Recipient)
		if err != nil || !c.IsRecovery(to) {
			return lockedf("credits may only go to the recovery address")
		}
		for _, credit := range m.Credits {
			if credit == nil {
				return lockedf("missing recovery send credit")
			}
			if credit.RetiredAmount == "" {
				continue
			}
			amount, err := regenmath.NewDecFromString(credit.RetiredAmount)
			if err != nil || !amount.IsZero() {
				return lockedf("recovery sends require tradable credits")
			}
		}
		return nil
	})
	l.Rules.Register(sdk.MsgTypeURL(&banktypes.MsgSend{}), func(c *core.Config, _ any, msg any, _ []byte) error {
		m := msg.(*banktypes.MsgSend)
		to, err := l.AddrBytes(m.ToAddress)
		if err != nil {
			return err
		}
		if !c.IsRecovery(to) {
			return lockedf("send to %s: only the recovery address is allowed", m.ToAddress)
		}
		return nil
	})
	l.Rules.Register(sdk.MsgTypeURL(&banktypes.MsgMultiSend{}), func(c *core.Config, _ any, msg any, _ []byte) error {
		for _, o := range msg.(*banktypes.MsgMultiSend).Outputs {
			to, err := l.AddrBytes(o.Address)
			if err != nil {
				return err
			}
			if !c.IsRecovery(to) {
				return lockedf("multi-send output %s: only the recovery address is allowed", o.Address)
			}
		}
		return nil
	})
	// The granter signs the revoke and is part of the grant key.
	l.Rules.Register(sdk.MsgTypeURL(&authz.MsgRevoke{}), func(_ *core.Config, _ any, _ any, _ []byte) error {
		return nil
	})
	// Undelegation and reward withdrawal require a safe reward receiver.
	l.Rules.Register(sdk.MsgTypeURL(&stakingtypes.MsgUndelegate{}), func(c *core.Config, ctx any, msg any, signer []byte) error {
		if err := sameAddr(l, msg.(*stakingtypes.MsgUndelegate).DelegatorAddress, signer); err != nil {
			return err
		}
		return safeWithdrawAddr(c, ctx, distr, signer)
	})
	// Cancel unbonding restores the wallet's own delegation and can pay rewards.
	l.Rules.Register(sdk.MsgTypeURL(&stakingtypes.MsgCancelUnbondingDelegation{}), func(c *core.Config, ctx any, msg any, signer []byte) error {
		if err := sameAddr(l, msg.(*stakingtypes.MsgCancelUnbondingDelegation).DelegatorAddress, signer); err != nil {
			return err
		}
		return safeWithdrawAddr(c, ctx, distr, signer)
	})
	l.Rules.Register(sdk.MsgTypeURL(&distrtypes.MsgWithdrawDelegatorReward{}), func(c *core.Config, ctx any, msg any, signer []byte) error {
		if err := sameAddr(l, msg.(*distrtypes.MsgWithdrawDelegatorReward).DelegatorAddress, signer); err != nil {
			return err
		}
		return safeWithdrawAddr(c, ctx, distr, signer)
	})
	l.Rules.Register(sdk.MsgTypeURL(&distrtypes.MsgSetWithdrawAddress{}), func(c *core.Config, _ any, msg any, signer []byte) error {
		m := msg.(*distrtypes.MsgSetWithdrawAddress)
		if err := sameAddr(l, m.DelegatorAddress, signer); err != nil {
			return err
		}
		w, err := l.AddrBytes(m.WithdrawAddress)
		if err != nil {
			return err
		}
		if !bytes.Equal(w, signer) && !c.IsRecovery(w) {
			return lockedf("withdraw address may only be the wallet or the recovery address")
		}
		return nil
	})
}

func safeWithdrawAddr(c *core.Config, ctx any, distr DistrReader, signer []byte) error {
	w, err := distr.GetDelegatorWithdrawAddr(ctx.(sdk.Context), signer)
	if err != nil {
		return err
	}
	if !bytes.Equal(w, signer) && !c.IsRecovery(w) {
		return lockedf("withdraw address %s is neither the wallet nor the recovery address; set it first", w)
	}
	return nil
}

// sameAddr requires a bech32 field of the message to be the signer itself.
func sameAddr(l *Lock, field string, signer []byte) error {
	b, err := l.AddrBytes(field)
	if err != nil {
		return err
	}
	if !bytes.Equal(b, signer) {
		return lockedf("address %s is not the signer", field)
	}
	return nil
}
