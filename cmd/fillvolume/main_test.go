package main

import (
	"math/big"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// tradeWith membangun satu UserTrade sintetis dari string desimal.
// Harga: PriceTicks memakai skala 10^9. Qty: skala 6 desimal.
func tradeWith(t *testing.T, symbolID uint32, matchID, side, price, qty string) models.UserTrade {
	t.Helper()
	priceRat, ok := new(big.Rat).SetString(price)
	if !ok {
		t.Fatalf("harga tidak valid: %s", price)
	}
	qtyRat, ok := new(big.Rat).SetString(qty)
	if !ok {
		t.Fatalf("qty tidak valid: %s", qty)
	}
	// ticks = harga * 1e9 (bulat, harga test kelipatan 1e-9).
	ticksRat := new(big.Rat).Mul(priceRat, big.NewRat(1000000000, 1))
	ticks := ticksRat.Num().Int64() / ticksRat.Denom().Int64()
	// scaled = qty * 1e6.
	scaledRat := new(big.Rat).Mul(qtyRat, big.NewRat(1000000, 1))
	scaled := scaledRat.Num().Int64() / scaledRat.Denom().Int64()
	return models.UserTrade{
		SymbolID: symbolID,
		MatchID:  matchID,
		Side:     side,
		Price:    models.MustPriceTicks(ticks),
		Qty:      models.MustQtyScaled(scaled).WithScale(6),
		TsNs:     "1796900000000000000",
	}
}

func TestAggregateDedup(t *testing.T) {
	buy1 := tradeWith(t, 7, "m1", "buy", "60.13", "4.979987")
	buy1dup := tradeWith(t, 7, "m1", "buy", "60.13", "4.979987") // duplikat match_id
	sell1 := tradeWith(t, 7, "m2", "sell", "60.21", "4.979987")
	buyOther := tradeWith(t, 3, "m1", "buy", "48415.00", "0.01") // match_id sama, simbol beda

	perSymbol, totalBuy, totalSell, unique, dups := aggregate([]models.UserTrade{buy1, buy1dup, sell1, buyOther})
	if unique != 3 {
		t.Errorf("unique: got %d, want 3", unique)
	}
	if dups != 1 {
		t.Errorf("dups: got %d, want 1", dups)
	}
	// buy: 4.979987*60.13 (= 299.446618...) + 0.01*48415 (= 484.15) = 783.5966...
	gotBuy, _ := totalBuy.Float64()
	if gotBuy < 783.596 || gotBuy > 783.597 {
		t.Errorf("totalBuy: got %.4f, want ~783.5966", gotBuy)
	}
	// sell: 4.979987*60.21 = 299.8459...
	gotSell, _ := totalSell.Float64()
	if gotSell < 299.845 || gotSell > 299.847 {
		t.Errorf("totalSell: got %.4f, want ~299.846", gotSell)
	}
	if len(perSymbol) != 2 {
		t.Errorf("perSymbol: got %d simbol, want 2", len(perSymbol))
	}
}

func TestAggregateEmpty(t *testing.T) {
	_, totalBuy, totalSell, unique, dups := aggregate(nil)
	if unique != 0 || dups != 0 {
		t.Errorf("empty: unique=%d dups=%d", unique, dups)
	}
	if totalBuy.Sign() != 0 || totalSell.Sign() != 0 {
		t.Error("empty: total harus 0")
	}
}
