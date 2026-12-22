package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
)

func main() {
	client, err := polyester.New(polyester.Config{
		Environment:      &polyester.TestnetEnvironment,
		APIKeyID:         os.Getenv("POLYESTER_API_KEY_ID"),
		APIPrivateKey:    auth.NewSecret(os.Getenv("POLYESTER_API_PRIVATE_KEY")),
		DefaultAccountID: func() *string { s := os.Getenv("POLYESTER_ACCOUNT_ID"); return &s }(),
	})
	if err != nil { fmt.Println("client:", err); os.Exit(1) }
	defer client.Close()
	ctx := context.Background()
	if err := client.WaitForCatalogs(ctx); err != nil { fmt.Println("catalog:", err); os.Exit(1) }
	for _, sym := range []string{"BTC-USDT", "ETH-USDT", "LTC-USDT", "SOL-USDT", "POL-USDT", "DOGE-USDT"} {
		kctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		book, err := client.Orderbook.Get(kctx, sym, 0)
		cancel()
		if err != nil || !book.Available || len(book.Bids) == 0 || len(book.Asks) == 0 {
			fmt.Printf("%-10s (tidak ada book)\n", sym)
			continue
		}
		var bb, ba string
		for i := range book.Bids { if bb == "" || book.Bids[i].Price.Ticks() > 0 { _ = i } }
		bestBid := book.Bids[0].Price.Format()
		bestAsk := book.Asks[0].Price.Format()
		for i := range book.Bids { if book.Bids[i].Price.Ticks() > book.Bids[0].Price.Ticks() { bestBid = book.Bids[i].Price.Format() } }
		for i := range book.Asks { if book.Asks[i].Price.Ticks() < book.Asks[0].Price.Ticks() { bestAsk = book.Asks[i].Price.Format() } }
		_ = bb; _ = ba
		fmt.Printf("%-10s bid=%s ask=%s\n", sym, bestBid, bestAsk)
	}
	_ = strings.TrimSpace
}
