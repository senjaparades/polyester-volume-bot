package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
)

func loadSecrets(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		log.Fatalf("baca secrets: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "$env:") {
			rest := strings.TrimPrefix(line, "$env:")
			parts := strings.SplitN(rest, "=", 2)
			if len(parts) == 2 {
				os.Setenv(strings.TrimSpace(parts[0]), strings.Trim(strings.TrimSpace(parts[1]), "\"'"))
			}
		}
	}
}

func main() {
	loadSecrets("../secrets.ps1")
	accountID := os.Getenv("POLYESTER_ACCOUNT_ID")
	client, err := polyester.New(polyester.Config{
		Environment:      &polyester.TestnetEnvironment,
		APIKeyID:         os.Getenv("POLYESTER_API_KEY_ID"),
		APIPrivateKey:    auth.NewSecret(os.Getenv("POLYESTER_API_PRIVATE_KEY")),
		DefaultAccountID: &accountID,
	})
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()
	ctx := context.Background()
	if err := client.WaitForCatalogs(ctx); err != nil {
		log.Fatal(err)
	}
	res, err := client.MarketOverview.List(ctx, nil, 200, "", false, "")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("=== pair USDC (quote USDC) + USDC/USDT ===")
	for _, m := range res.Markets {
		if !strings.HasSuffix(m.Symbol, "-USDC") && m.Symbol != "USDC-USDT" {
			continue
		}
		vol := 0.0
		if m.Volume24HUsdScaled != nil {
			vol, _ = strconv.ParseFloat(*m.Volume24HUsdScaled, 64)
		}
		last, _ := strconv.ParseFloat(m.LastPrice.Format(), 64)
		idx, _ := strconv.ParseFloat(m.IndexPrice.Format(), 64)
		fmt.Printf("%-12s last=%.6g index=%.6g change24=%d bps vol24=%.0f\n", m.Symbol, last, idx, m.Change24hBps, vol)
	}
	fmt.Println("\n=== bandingkan ETH/SOL USDT vs USDC + spread book ===")
	for _, sym := range []string{"USDC-USDT", "ETH-USDC", "SOL-USDC", "ETH-USDT", "SOL-USDT"} {
		bctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		book, berr := client.Orderbook.Get(bctx, sym, 0)
		cancel()
		if berr != nil || !book.Available || len(book.Bids) == 0 || len(book.Asks) == 0 {
			fmt.Printf("%-10s book tidak tersedia: %v\n", sym, berr)
			continue
		}
		bestBid, bestAsk := -1.0, math.MaxFloat64
		for _, l := range book.Bids {
			if p, e := strconv.ParseFloat(l.Price.Format(), 64); e == nil && p > bestBid {
				bestBid = p
			}
		}
		for _, l := range book.Asks {
			if p, e := strconv.ParseFloat(l.Price.Format(), 64); e == nil && p < bestAsk {
				bestAsk = p
			}
		}
		mid := (bestBid + bestAsk) / 2
		spreadBps := (bestAsk - bestBid) / mid * 10000
		fmt.Printf("%-10s bid=%.6g ask=%.6g spread=%.2f bps\n", sym, bestBid, bestAsk, spreadBps)
	}
}
