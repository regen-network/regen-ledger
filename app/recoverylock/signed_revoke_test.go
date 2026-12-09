//go:build recoverylock_test

package recoverylock_test

import (
	"testing"

	"cosmossdk.io/x/feegrant"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

func TestSignedAuthzRevoke(t *testing.T) {
	ownerKey := testKey("listed-0")
	otherOwnerKey := testKey("listed-1")
	payerKey := testKey("fee-payer-0")
	granteeKey := testKey("revoke-grantee")
	owner, otherOwner, payer, grantee := testAddr(ownerKey), testAddr(otherOwnerKey), testAddr(payerKey), testAddr(granteeKey)

	msgType := sdk.MsgTypeURL(&banktypes.MsgSend{})
	revoke := &authz.MsgRevoke{Granter: owner.String(), Grantee: grantee.String(), MsgTypeUrl: msgType}
	otherRevoke := &authz.MsgRevoke{Granter: otherOwner.String(), Grantee: grantee.String(), MsgTypeUrl: msgType}
	nested := authz.NewMsgExec(grantee, []sdk.Msg{revoke})

	for _, tc := range []struct {
		name      string
		msg       sdk.Msg
		payer     sdk.AccAddress
		granter   sdk.AccAddress
		fee       sdk.Coins
		keys      []cryptotypes.PrivKey
		wantError string
	}{
		{"configured_payer", revoke, payer, nil, coins(750), []cryptotypes.PrivKey{ownerKey, payerKey}, ""},
		{"missing_payer", revoke, nil, nil, coins(750), []cryptotypes.PrivKey{ownerKey}, "fee must be paid by one of the configured fee payers"},
		{"unconfigured_payer", revoke, grantee, nil, coins(750), []cryptotypes.PrivKey{ownerKey, granteeKey}, "fee must be paid by one of the configured fee payers"},
		{"fee_granter", revoke, payer, grantee, coins(750), []cryptotypes.PrivKey{ownerKey, payerKey}, "fee grants are not allowed"},
		{"zero_fee", revoke, payer, nil, nil, []cryptotypes.PrivKey{ownerKey, payerKey}, "recovery fee must be positive"},
		{"nested", &nested, payer, nil, coins(750), []cryptotypes.PrivKey{granteeKey, payerKey}, "listed accounts require a top-level recovery message"},
		{"different_grant_owner", otherRevoke, payer, nil, coins(750), []cryptotypes.PrivKey{ownerKey, payerKey}, "pubKey does not match signer address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, ctx := signedApp(t, 2, ownerKey, otherOwnerKey, payerKey, granteeKey)
			for _, granter := range []sdk.AccAddress{owner, otherOwner} {
				require.NoError(t, a.AuthzKeeper.SaveGrant(ctx, grantee, granter, authz.NewGenericAuthorization(msgType), nil))
			}
			if tc.msg == &nested {
				require.NoError(t, a.AuthzKeeper.SaveGrant(ctx, grantee, owner, authz.NewGenericAuthorization(sdk.MsgTypeURL(revoke)), nil))
			}
			if tc.granter != nil {
				require.NoError(t, a.FeeGrantKeeper.GrantAllowance(ctx, tc.granter, payer, &feegrant.BasicAllowance{SpendLimit: coins(2000)}))
			}
			ownerBefore := a.BankKeeper.GetBalance(ctx, owner, "uregen")
			otherBefore := a.BankKeeper.GetBalance(ctx, otherOwner, "uregen")

			tx := signedTxWithFee(t, a, ctx, []sdk.Msg{tc.msg}, tc.fee, tc.payer, tc.granter, tc.keys...)
			result, err := a.FinalizeBlock(&abci.RequestFinalizeBlock{Height: 2, Time: ctx.BlockTime(), Txs: [][]byte{tx}})
			require.NoError(t, err)
			require.Len(t, result.TxResults, 1)
			_, err = a.Commit()
			require.NoError(t, err)
			committed := a.NewUncachedContext(false, cmtproto.Header{})

			grant, _ := a.AuthzKeeper.GetAuthorization(committed, grantee, owner, msgType)
			if tc.wantError == "" {
				require.Zero(t, result.TxResults[0].Code, result.TxResults[0].Log)
				require.Nil(t, grant)
			} else {
				require.NotZero(t, result.TxResults[0].Code)
				require.Contains(t, result.TxResults[0].Log, tc.wantError)
				require.NotNil(t, grant)
			}
			otherGrant, _ := a.AuthzKeeper.GetAuthorization(committed, grantee, otherOwner, msgType)
			require.NotNil(t, otherGrant)
			require.Equal(t, ownerBefore, a.BankKeeper.GetBalance(committed, owner, "uregen"))
			require.Equal(t, otherBefore, a.BankKeeper.GetBalance(committed, otherOwner, "uregen"))
		})
	}
}
