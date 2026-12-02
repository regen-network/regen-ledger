package recoverylock

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
	markettypes "github.com/regen-network/regen-ledger/x/ecocredit/v4/marketplace/types/v1"
)

// SellOrderReader reads the owner of escrowed ecocredits.
type SellOrderReader interface {
	SellOrder(context.Context, *markettypes.QuerySellOrderRequest) (*markettypes.QuerySellOrderResponse, error)
}

// SetSellOrderReader supplies the marketplace keeper.
func (l *Lock) SetSellOrderReader(reader SellOrderReader) { l.market = reader }

func (l *Lock) checkSellOrders(ctx sdk.Context, msg sdk.Msg) error {
	buy, ok := msg.(*markettypes.MsgBuyDirect)
	if !ok {
		return nil
	}
	for _, order := range buy.Orders {
		if order == nil {
			continue
		}
		sale, err := l.market.SellOrder(ctx, &markettypes.QuerySellOrderRequest{SellOrderId: order.SellOrderId})
		if err != nil {
			// The message server validates orders in its execution context.
			continue
		}
		seller, err := l.AddrBytes(sale.SellOrder.Seller)
		if err != nil {
			return err
		}
		if l.Cfg.IsListed(seller) {
			return lockedf("credits escrowed by a listed seller cannot be purchased")
		}
	}
	return nil
}
